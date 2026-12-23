// The screen and the kit's own programs against the REAL server: the owner is a person in the browser, the agent is the real
// `opskit mcp` (a seat registers, reads and posts through it) and the real `opskit wait` (held until something happens to the
// seat). What this adds to the other real-server tests is the other side of every wire: the words the kit gets back.
//
// The kit is built from the public module version go.mod requires, with `go install` into a temp directory (as
// internal/rooms/e2e_test.go does, and skipped the same way when there is no network). It runs in a sandbox: its home, config
// and data folders are in the test's temp directory and its environment holds only what is named below. Its processes end by
// their handle. The two kinds of process (mcp, wait) are started one after the other.
import { execFileSync, spawn, type ChildProcessWithoutNullStreams } from "node:child_process";
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { createServer, request as forward, type Server } from "node:http";
import type { AddressInfo } from "node:net";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { createInterface } from "node:readline";
import { fileURLToPath } from "node:url";
import { expect, test } from "@playwright/test";
import { SCENARIO_MACHINE } from "../tests/roomsScenario";
import { origin, serverAt, watchCsp } from "./harness";
import { startReal, type Real } from "./realServer";
import { listenFor } from "./tlsFront.mjs";

const PORT = 8; // not one of the config's servers: this file owns port 8 (harness.ts origin)
const ROOT = fileURLToPath(new URL("../../", import.meta.url));
test.use(serverAt(PORT));

const OFFLINE = ["dial tcp", "no such host", "proxy.golang.org", "connection refused", "i/o timeout"];
const exe = (n: string) => (process.platform === "win32" ? `${n}.exe` : n);

let real: Real;
let tmpRoot = "";
let binDir = "";
let env: Record<string, string> = {};
let tap: WaitTap;
const kids: ChildProcessWithoutNullStreams[] = [];

/**
 * A loopback tap between `opskit wait` and the server (test code only; the mcp process calls the server itself). It
 * forwards every request unchanged and notes, in order, when a wait call (POST /v1/rooms/wait) has been written to the
 * server and when it was answered. The test acts only while a wait call is open, and then checks that the call that
 * woke the agent was already open when it acted: the held-wait path, not a wait that found the turn already queued.
 * What it cannot see: a call written to the server but not yet looked at there (the server reports no held wait).
 */
class WaitTap {
  private events: { kind: "open" | "answer" | "gone" | "mark"; call: number }[] = [];
  private changed = new Set<() => void>();
  private calls = 0;
  private server: Server;
  url = "";
  constructor(target: URL) {
    this.server = createServer((req, res) => {
      const call = ++this.calls;
      const isWait = req.method === "POST" && req.url?.split("?")[0] === "/v1/rooms/wait";
      const up = forward({ host: target.hostname, port: target.port, method: req.method, path: req.url, headers: { ...req.headers, host: target.host } }, (answer) => {
        res.writeHead(answer.statusCode ?? 502, answer.headers);
        answer.pipe(res);
        answer.on("end", () => isWait && this.note("answer", call));
      });
      up.on("finish", () => isWait && this.note("open", call));
      up.on("error", () => res.destroy());
      res.on("close", () => {
        if (isWait && !this.events.some((e) => e.call === call && e.kind === "answer")) this.note("gone", call);
        up.destroy();
      });
      req.pipe(up);
    });
  }
  async start() {
    await new Promise<void>((r) => this.server.listen(0, "127.0.0.1", r));
    this.url = `http://127.0.0.1:${(this.server.address() as AddressInfo).port}`;
  }
  stop() {
    this.server.closeAllConnections();
    return new Promise<void>((r) => this.server.close(() => r()));
  }
  private note(kind: "open" | "answer" | "gone" | "mark", call: number) {
    this.events.push({ kind, call });
    this.changed.forEach((f) => f());
  }
  private openCalls() {
    const ended = new Set(this.events.filter((e) => e.kind !== "open" && e.kind !== "mark").map((e) => e.call));
    return this.events.filter((e) => e.kind === "open" && !ended.has(e.call)).map((e) => e.call);
  }
  /** Resolves when a wait call is open at the server: written to it and not yet answered. */
  held(): Promise<void> {
    return new Promise((r) => {
      const check = () => this.openCalls().length > 0 && (this.changed.delete(check), r());
      this.changed.add(check);
      check();
    });
  }
  /** Marks this point in the order of wait calls (the test's action); returns the mark. */
  mark(): number {
    this.note("mark", 0);
    return this.events.length - 1;
  }
  /** Whether the last answered wait call was open before the mark and answered after it. */
  answeredAcross(mark: number): boolean {
    const last = this.events.map((e, i) => ({ ...e, i })).filter((e) => e.kind === "answer").at(-1);
    if (!last || last.i < mark) return false;
    return this.events.findIndex((e) => e.kind === "open" && e.call === last.call) < mark;
  }
}

function go(args: string[], extra: Record<string, string> = {}): string {
  const clean = { ...process.env, GOWORK: "off", CGO_ENABLED: "0", GOFLAGS: "", ...extra };
  try {
    return execFileSync("go", args, { cwd: ROOT, env: clean, encoding: "utf8", stdio: ["ignore", "pipe", "pipe"] }).trim();
  } catch (e) {
    const text = String((e as { stderr?: string }).stderr ?? e);
    test.skip(OFFLINE.some((o) => text.includes(o)), `go ${args.join(" ")} needs the network`);
    throw e;
  }
}

test.beforeAll(async () => {
  test.setTimeout(300_000);
  tmpRoot = mkdtempSync(join(tmpdir(), "cockpit-e2e-kit-"));
  binDir = join(tmpRoot, "bin");
  const version = go(["list", "-m", "-f", "{{.Version}}", "github.com/hive-controls/ops-kit"]);
  go(["install", `github.com/hive-controls/ops-kit/cmd/opskit@${version}`], { GOBIN: binDir });
  real = await startReal(origin(PORT));
  const dir = (n: string) => {
    const p = join(real.dir, n);
    mkdirSync(p, { recursive: true });
    return p;
  };
  const home = dir("home");
  const cfg = dir("kit-config");
  const data = dir("kit-data");
  writeFileSync(join(cfg, "profile.yaml"), "version: 1\ndaemon:\n  update_check: false\n");
  env = {
    PATH: process.env.PATH ?? "",
    ...(process.platform === "win32" ? { SystemRoot: process.env.SystemRoot ?? "", windir: process.env.windir ?? "", TEMP: process.env.TEMP ?? "", TMP: process.env.TMP ?? "" } : {}),
    HOME: home,
    USERPROFILE: home,
    APPDATA: join(home, "appdata"),
    LOCALAPPDATA: join(home, "local"),
    XDG_CONFIG_HOME: cfg,
    XDG_DATA_HOME: data,
    OPSKIT_CONFIG_DIR: cfg,
    OPSKIT_DATA_DIR: data,
    OPSKIT_COCKPIT_API_URL: `http://${listenFor(origin(PORT)).listen}`, // the kit calls the server itself, never through a front
    OPSKIT_COCKPIT_MACHINE_ID: SCENARIO_MACHINE,
    OPSKIT_COCKPIT_INGEST_TOKEN: real.token,
    OPSKIT_COCKPIT_READ_TOKEN: real.readToken,
  };
  tap = new WaitTap(new URL(`http://${listenFor(origin(PORT)).listen}`)); // where the kit's own calls go
  await tap.start();
});

test.afterAll(async () => {
  // Our own children, by their handles; Windows keeps a running program's files, so wait until they have exited.
  await Promise.all(kids.filter((k) => k.exitCode === null).map((k) => new Promise<void>((r) => (k.once("exit", () => r()), k.kill()))));
  await tap?.stop();
  await real?.stop();
  if (tmpRoot) rmSync(tmpRoot, { recursive: true, force: true });
});

/** One `opskit mcp` process: JSON-RPC lines over its pipes, as an agent's host speaks them. */
class Agent {
  private proc: ChildProcessWithoutNullStreams;
  private n = 0;
  private pending = new Map<number, (m: Rpc) => void>();
  constructor(session: string) {
    this.proc = spawn(join(binDir, exe("opskit")), ["mcp"], { env: { ...env, CLAUDE_CODE_SESSION_ID: session, CLAUDE_SESSION_ID: session }, cwd: real.dir }) as ChildProcessWithoutNullStreams;
    kids.push(this.proc);
    this.proc.stderr.resume(); // an unread pipe would stop the child when it fills
    createInterface({ input: this.proc.stdout }).on("line", (l) => {
      const m = JSON.parse(l) as Rpc;
      this.pending.get(m.id)?.(m);
    });
  }
  rpc(method: string, params: unknown): Promise<Rpc> {
    const id = ++this.n;
    const answer = new Promise<Rpc>((res) => this.pending.set(id, res));
    this.proc.stdin.write(`${JSON.stringify({ jsonrpc: "2.0", id, method, params })}\n`);
    return answer;
  }
  async tool(name: string, args: unknown) {
    const m = await this.rpc("tools/call", { name, arguments: args });
    return { text: (m.result?.content ?? []).map((c) => c.text).join("\n"), error: Boolean(m.result?.isError || m.error) };
  }
}
interface Rpc { id: number; result?: { content?: { text: string }[]; isError?: boolean }; error?: unknown }

/** What `opskit wait --json` says happened: the data of its envelope (the kit's waitOutcome, cmd/opskit/wait.go). */
interface WaitResult { source?: string; woken?: boolean; timed_out?: boolean; waiting?: string[] }
interface Waited { out: string; code: number | null; result: WaitResult | null; ms: number }

/** A held `opskit wait` for a seat, through the tap: it ends when something happens to the seat, or at the timeout. */
const wait = (seat: string, secs: number) =>
  new Promise<Waited>((res) => {
    const t = Date.now();
    const p = spawn(join(binDir, exe("opskit")), ["wait", "--seat", seat, "--timeout", String(secs), "--json"], { env: { ...env, OPSKIT_COCKPIT_API_URL: tap.url }, cwd: real.dir }) as ChildProcessWithoutNullStreams;
    kids.push(p);
    let stdout = "";
    let stderr = "";
    p.stdout.on("data", (b) => (stdout += b));
    p.stderr.on("data", (b) => (stderr += b));
    p.on("exit", (code) => {
      let result: WaitResult | null = null;
      try {
        result = (JSON.parse(stdout) as { data?: WaitResult }).data ?? null;
      } catch {
        result = null;
      }
      res({ out: `${stdout}${stderr}`, code, result, ms: Date.now() - t });
    });
  });

/**
 * The wait's own answer, never the clock: it exited 0 and says it was woken by the Cockpit for this room, not timed out;
 * and the call that woke it was open at the server before the owner acted (the held-wait path). The time is logged only.
 */
function expectWoken(label: string, w: Waited, room: string, acted: number) {
  console.log(`kit wait (${label}): ${w.result?.woken ? "woken" : "not woken"} after ${w.ms} ms`);
  expect(w.code, `opskit wait exited 0\n${w.out}`).toBe(0);
  expect(w.result, `opskit wait answered with its JSON envelope\n${w.out}`).not.toBeNull();
  expect({ woken: w.result!.woken, timed_out: w.result!.timed_out, source: w.result!.source }, `${label}: the wait was woken by the Cockpit, not timed out\n${w.out}`).toEqual({ woken: true, timed_out: false, source: "cockpit" });
  expect(w.result!.waiting, `${label}: the wake names the room`).toContain(room);
  expect(tap.answeredAcross(acted), `${label}: the wait call that woke the agent was held at the server when the owner acted`).toBe(true);
}

test("the owner in the browser, an agent through the kit's own mcp and wait", async ({ page }) => {
  test.setTimeout(240_000);
  const csp = await watchCsp(page);
  const agent = new Agent("kit-session-a");
  await agent.rpc("initialize", { protocolVersion: "2025-06-18", capabilities: {}, clientInfo: { name: "e2e", version: "1" } });
  expect((await agent.tool("room_manage", { action: "register", handle: "alpha" })).error).toBe(false);

  // The agent proposes a room and waits; the owner sees its purpose, approves it in the browser, and opens it.
  expect((await agent.tool("room_manage", { action: "request", kind: "create", name: "設計会議", purpose: "Agree on the cache design.", note: "two open points" })).error).toBe(false);
  await page.context().addCookies(real.cookies);
  await page.goto("/rooms");
  await expect(page.getByText("Agree on the cache design.").first()).toBeVisible({ timeout: 15_000 });
  await page.getByRole("button", { name: "Approve…" }).first().click();
  // The agent's wait is held at the server (the tap saw its call written and not answered) before the owner approves.
  const approval = wait("alpha", 60);
  await tap.held();
  const approvedAt = tap.mark();
  await page.getByRole("dialog", { name: "Approve this new room?" }).getByRole("button", { name: "Approve and create the room" }).click();
  await page.getByRole("link", { name: /設計会議/ }).click();
  await expect(page).toHaveURL(/\/rooms\/room-[0-9a-f]{8}$/);
  const room = new URL(page.url()).pathname.split("/").pop()!;
  await expect(page.locator(".room__purpose")).toContainText("Agree on the cache design.");
  const asked = page.locator(".turnline", { hasText: "(you asked)" });
  await expect(asked).toHaveCount(1, { timeout: 10_000 }); // the approval gives the seat that asked a turn

  // The approval ends the agent's wait, and its first read of the room says what the room is.
  expectWoken("approval", await approval, room, approvedAt);
  const first = await agent.tool("room_read", { room });
  expect(first.text).toContain("Purpose: Agree on the cache design.");
  expect(first.text).toMatch(/owner asked/i);
  expect((await agent.tool("room_post", { room, text: "Here: the two open points are size and expiry.", doing: "opening the room" })).error).toBe(false);
  await expect(page.locator('.turnline[data-turn-status="replied"]', { hasText: "(you asked)" })).toHaveCount(1, { timeout: 10_000 });

  // A held `opskit wait` is woken by the owner's message with a mention, typed in the browser.
  await page.getByRole("combobox", { name: "Message to the room" }).fill("@alpha which cache do you suggest?");
  const held = wait("alpha", 40);
  await tap.held(); // the wait is held at the server before the message is sent
  const sentAt = tap.mark();
  await page.getByRole("button", { name: "Send", exact: true }).click();
  expectWoken("mention", await held, room, sentAt);
  expect((await agent.tool("room_read", { room })).text).toContain("which cache do you suggest?");

  // The agent answers and asks the owner: the ask card appears in the page, live.
  expect((await agent.tool("room_post", { room, text: "An LRU with a size limit. @owner is 64 MB fine?", doing: "choosing the cache" })).error).toBe(false);
  await expect(page.getByText("An LRU with a size limit.")).toBeVisible({ timeout: 10_000 });
  const card = page.getByRole("group", { name: "Request to you from @alpha" });
  await expect(card).toBeVisible({ timeout: 10_000 });
  await expect(page.getByTestId("prompts-words")).toContainText("1 prompt waiting for your review");

  // The owner answers from the composer: the card goes, and the navigator agrees (the server sends no prompts at all now).
  await page.getByRole("combobox", { name: "Message to the room" }).fill("@alpha yes, 64 MB is fine.");
  await page.getByRole("button", { name: "Send", exact: true }).click();
  await expect(page.getByTestId("prompts-words")).toContainText("Nothing waits on you", { timeout: 10_000 });
  await expect(card).toHaveCount(0);
  expect((await agent.tool("room_read", { room })).text).toContain("64 MB is fine");
  expect((await agent.tool("room_manage", { action: "pass", room })).error).toBe(false); // the turn that answer started ends

  // The owner gives the seat a turn although it has read everything; the agent is told the owner asked.
  const seat = page.locator('[data-seat="alpha"]');
  await seat.getByRole("button", { name: /Manage/ }).click();
  const heldAgain = wait("alpha", 40);
  await tap.held();
  const turnAt = tap.mark();
  await seat.getByRole("button", { name: "Take a turn" }).click();
  await expect(asked).toHaveCount(2, { timeout: 10_000 });
  expectWoken("owner's turn", await heldAgain, room, turnAt);
  const forced = await agent.tool("room_read", { room });
  expect(forced.text).toMatch(/owner asked/i);
  const posted = await agent.tool("room_post", { room, text: "Nothing to add, the owner's answer stands.", doing: "checking" });
  expect(posted.error, posted.text).toBe(false);
  await expect(page.locator('.turnline[data-turn-status="replied"]', { hasText: "(you asked)" })).toHaveCount(2, { timeout: 10_000 });

  expect(await csp.violations()).toEqual([]);
});
