// Memory search and the read-only Bus inbox against the REAL ops-cockpit
// binary: nothing about the server is mocked. The data is seeded through the
// real API with a machine token issued at run time by `ops-cockpit token issue`
// (the "seeded" server of playwright.config.ts, whose data directory this file
// knows); the browser signs in with the login secret the config generated. No
// credential is a literal in this file and none is printed.
import AxeBuilder from "@axe-core/playwright";
import { execFileSync } from "node:child_process";
import { existsSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { request as playwrightRequest, expect, test, type APIRequestContext, type Cookie, type Locator, type Page } from "@playwright/test";
import type { BusEnvelope, FleetMemorySearchResponse } from "../src/generated/cockpitapi";
import { nextControl, origin, serverAt, tls, watchCsp } from "./harness";

const PORT = 3; // the config's seeded server (harness.ts origin); the WebKit project's has a data directory of its own
const dataDir = () => `${process.env.COCKPIT_E2E_SEEDED_DATA!}${tls() ? "-tls" : ""}`;
const LOGIN = process.env.COCKPIT_E2E_LOGIN_SECRET!;
const EXE = fileURLToPath(new URL(`../../ops-cockpit${process.platform === "win32" ? ".exe" : ""}`, import.meta.url));

test.use(serverAt(PORT));
test.describe.configure({ mode: "serial" });

const LONG_MARK = "END-OF-LONG-BODY";
const HOSTILE_TITLE = '<img src=x onerror="window.__pwned=1"> hostile \u202Etitle';

let machine: APIRequestContext; // authenticated as a machine, for seeding and for waking the inbox
let cookies: Cookie[] = []; // the browser session

function memoryEntry(id: string, o: Partial<Record<string, unknown>>) {
  return { id, action: "decision", subtype: "decision", top_type: "decision", body: "", narrative: "", summary: "", content_hash: `hash-${id}`, created_at: "2026-12-10T12:00:00Z", machine_id: "seed-a", machine_label: "", origin_id: `origin-${id}`, repo: "example-app", runtime: "", scope: "", tags: [], thread_id: "", ...o };
}

async function post(path: string, body: unknown, expected: number[] = [200, 201, 204]) {
  const res = await machine.post(path, { data: body });
  expect(expected, `${path} answered ${res.status()}: ${await res.text()}`).toContain(res.status());
}

const message = (n: number, project: string, o: Partial<BusEnvelope> = {}) => ({
  id: `e2e-${project}-${String(n).padStart(3, "0")}`,
  to_project: project,
  from_project: "svc-a",
  kind: "note",
  subject: `Seeded message ${String(n).padStart(3, "0")} for ${project}`,
  body: `Body of message ${n}.`,
  machine_id: "seed-a",
  ...o,
});

test.beforeAll(async () => {
  const BASE = origin(PORT);
  const ignoreHTTPSErrors = tls();
  if (!existsSync(EXE)) throw new Error(`${EXE} not found: run \`make build\` first`);
  // A machine token, created now; it exists only in this process's memory.
  const env = { ...process.env };
  for (const k of Object.keys(env)) if (k.startsWith("OPS_COCKPIT_") || k.startsWith("COCKPIT_E2E_LOGIN")) delete env[k];
  const token = execFileSync(EXE, ["token", "issue", "--machine-id", "seed-a", "--data-dir", dataDir()], { encoding: "utf8", env, stdio: ["ignore", "pipe", "pipe"] }).trim();
  machine = await playwrightRequest.newContext({ baseURL: BASE, ignoreHTTPSErrors, extraHTTPHeaders: { Authorization: `Bearer ${token}` } });

  await post("/v1/fleet/nodes", { label: "seed-host", inventory: { version: 1, os: "linux", arch: "amd64", collected_at: new Date().toISOString(), repos: [{ slug: "example-app", exists: true }, { slug: "example-lib", exists: true }] } });

  const long = Array.from({ length: 12 }, (_, i) => `latencybudget paragraph ${i} ` + "words ".repeat(300)).join("\n") + `\n${LONG_MARK}`;
  for (const e of [
    memoryEntry("e2e-mem-tier", { summary: "Pin reviewer agents to the high tier", narrative: "Reviewers run on the high tier only.", body: "Reviewers need the strongest model.\n```sh\nopskit sync\n```\nSee https://docs.example.com/tiers for the table.", tags: ["tier", "agents"] }),
    memoryEntry("e2e-mem-lib", { repo: "example-lib", summary: "Release checklist for the library", narrative: "Tag, build, publish.", body: "Use the tier of the day.", tags: ["release"] }),
    memoryEntry("e2e-mem-json", { summary: "Structured decision record", narrative: '{"decision":"pin","tier":"high"}', body: "tierjson" }),
    memoryEntry("e2e-mem-long", { summary: "Latency budget notes", narrative: "latencybudget ".repeat(400), body: long }),
    memoryEntry("e2e-mem-hostile", {
      summary: HOSTILE_TITLE,
      narrative: '<script>window.__pwned=2</script> [x](javascript:alert(1))',
      body: 'hostile <a href="javascript:alert(3)">click</a>\n<img src=x onerror="window.__pwned=4">\nbidi \u202Eevil\u200B text javascript:alert(5)',
      tags: ["<b>bold</b>"],
      repo: "example-app",
    }),
  ]) await post("/v1/memory", [e]);

  // Bus: 120 messages for one project (three pages of 50), a few for other projects, one of each status.
  for (let start = 1; start <= 120; start += 50) {
    await post("/v1/bus/messages", Array.from({ length: Math.min(50, 121 - start) }, (_, i) => message(start + i, "example-app")));
  }
  await post("/v1/bus/messages", [message(1, "other-app"), message(2, "other-app")]);
  await post("/v1/bus/messages", [
    message(1, "status-app", { subject: "Finished job" }),
    message(2, "status-app", { subject: "Broken job" }),
    message(3, "status-app", { subject: "Running job" }),
    message(4, "status-app", { subject: "Waiting job" }),
  ]);
  const claim = (n: number) => post("/v1/bus/claim", { agent: "worker", id: `e2e-status-app-00${n}`, lease_seconds: 900 });
  await claim(1);
  await post("/v1/bus/complete", { agent: "worker", id: "e2e-status-app-001", note: "", outcome: "done" });
  await claim(2);
  await post("/v1/bus/complete", { agent: "worker", id: "e2e-status-app-002", note: "boom: the disk was full", outcome: "failed" });
  await claim(3);
  await post("/v1/bus/messages", [
    message(1, "wake-app", { subject: "Before the wake" }),
    message(1, "hostile-app", { kind: "alert", subject: '<img src=x onerror="window.__pwned=5"> alert \u202Eevil', body: 'run <script>window.__pwned=6</script>\n[x](javascript:alert(7)) https://docs.example.com/alert\n```sh\nrm -rf ~\n```' }),
  ]);

  // The browser's session: one sign-in for the whole file (the form's rate limit is five attempts).
  const web = await playwrightRequest.newContext({ baseURL: BASE, ignoreHTTPSErrors });
  const res = await web.post("/v1/session", { data: { login_secret: LOGIN } });
  expect(res.status()).toBe(204);
  cookies = (await web.storageState()).cookies;
  await web.dispose();
});

test.afterAll(async () => {
  await machine?.dispose();
});

test.beforeEach(async ({ context }) => {
  await context.addCookies(cookies);
});

// ---- helpers ---------------------------------------------------------------

async function axeClean(page: Page, label: string) {
  for (const scheme of ["light", "dark"] as const) {
    await page.emulateMedia({ colorScheme: scheme });
    const results = await new AxeBuilder({ page }).withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "best-practice"]).analyze();
    const bad = results.violations.filter((v) => v.impact === "serious" || v.impact === "critical");
    expect(bad.map((v) => `${v.id}: ${v.nodes.map((n) => n.target.join(" ")).join(" | ")}`), `${label}, ${scheme}`).toEqual([]);
  }
}

/** Tabs until `target` has focus: how a keyboard-only user reaches a control. */
async function tabTo(page: Page, target: Locator, max = 40) {
  for (let i = 0; i < max; i++) {
    if (await target.evaluate((el) => el === document.activeElement).catch(() => false)) return;
    await nextControl(page);
  }
  throw new Error("the control was not reached with Tab");
}

const requestsTo = (page: Page, prefix: string) => {
  const seen: { method: string; url: URL }[] = [];
  page.on("request", (r) => {
    const url = new URL(r.url());
    if (url.pathname.startsWith(prefix)) seen.push({ method: r.method(), url });
  });
  return seen;
};
const results = (page: Page) => page.getByRole("list", { name: "Results" }).locator("li.result");
const busRows = (page: Page) => page.getByRole("table", { name: /Bus messages/ }).locator("tbody tr");
const pwned = (page: Page) => page.evaluate(() => (window as unknown as { __pwned?: unknown }).__pwned);

// ---- Memory ----------------------------------------------------------------

test.describe("Memory search", () => {
  test("before a search: the scope panel, the Keyword label, the command, and no list; then a search with hits shows rank, not scores, and is keyboard-and-axe clean", async ({ page }) => {
    const csp = await watchCsp(page);
    const memory = requestsTo(page, "/v1/memory");
    await page.goto("/memory");
    await expect(page.getByRole("heading", { level: 1, name: "Memory" })).toBeVisible();
    await expect(page.getByTestId("memory-before")).toContainText("Keyword match only, not semantic.");
    await expect(page.getByTestId("memory-mode")).toContainText("Keyword");
    await expect(page.getByText('opskit memory search "<query>" --fleet')).toBeVisible();
    await expect(page.getByRole("list", { name: "Results" })).toHaveCount(0);
    expect(memory).toEqual([]); // nothing was searched
    await axeClean(page, "memory-before");

    await page.getByRole("searchbox", { name: "Search memory" }).fill("tier");
    await page.getByRole("search", { name: "Search memory" }).getByRole("button", { name: "Search" }).click();
    await expect(results(page).first()).toBeVisible();
    await expect(page).toHaveURL(/\/memory\?q=tier$/);
    await expect(page.getByTestId("memory-summary")).toContainText(/^\d+ keyword results? for “tier”, ordered by keyword rank/);
    await expect(page.getByText('opskit memory search "tier" --fleet')).toBeVisible(); // parity: the equivalent verb
    const first = results(page).first();
    await expect(first).toContainText("Pin reviewer agents to the high tier");
    await expect(first).toContainText("example-app");
    await expect(first).toContainText("decision");
    await expect(first).toContainText("tier");
    // A score is never in the list (MS-4): only inside the closed disclosure.
    await expect(page.getByRole("list", { name: "Results" })).not.toContainText(/score|%/);
    await expect(page.locator(".ranking")).not.toHaveAttribute("open", "");
    expect(memory.filter((r) => r.method !== "GET")).toEqual([]);
    await axeClean(page, "memory-results");
    expect(await csp.violations()).toEqual([]);
    expect(csp.consoleErrors).toEqual([]);
  });

  test("a repo filter narrows the search and no hits says so with a way to remove the filter", async ({ page }) => {
    await page.goto("/memory?q=tier&repo=example-lib");
    await expect(results(page)).toHaveCount(1);
    await expect(results(page).first()).toContainText("Release checklist for the library");
    await page.goto("/memory?q=latencybudget&repo=example-lib");
    await expect(page.getByText("No keyword matches for “latencybudget”.")).toBeVisible();
    await expect(page.getByTestId("memory-none")).not.toContainText(/no entries|empty/i);
    await axeClean(page, "memory-none");
    await page.getByRole("button", { name: /^Repo: example-lib/ }).click();
    await expect(page).toHaveURL(/\/memory\?q=latencybudget$/);
    await expect(results(page)).toHaveCount(1);
    await page.goto("/memory?q=zzznosuchwordzzz");
    await expect(page.getByText("No keyword matches for “zzznosuchwordzzz”.")).toBeVisible();
  });

  test("a truncated hit says so, and opens to the whole entry from GET /v1/memory/{id}", async ({ page }) => {
    // The server's side of it: the hit is shortened and marked, the entry is whole.
    const api = await page.request.get("/v1/memory/search?q=latencybudget");
    const hits = ((await api.json()) as FleetMemorySearchResponse).results ?? [];
    expect(hits).toHaveLength(1);
    expect(hits[0]!.truncated).toBe(true);
    expect(hits[0]!.body ?? "").not.toContain(LONG_MARK);

    const memory = requestsTo(page, "/v1/memory");
    await page.goto("/memory?q=latencybudget");
    const row = results(page).first();
    await expect(row).toContainText("Shortened in this list");
    await expect(row).toContainText("Open the entry to read the full text.");
    await row.getByRole("link", { name: "Latency budget notes" }).click();
    await expect(page).toHaveURL(/\/memory\/e2e-mem-long\?q=latencybudget$/);
    await expect(page.getByRole("heading", { level: 1, name: "Latency budget notes" })).toBeFocused();
    // The entry is whole; the page starts with the first 8,000 characters and says how to read the rest.
    const body = page.getByRole("group", { name: "Body" });
    await expect(body).not.toContainText(LONG_MARK);
    await body.getByRole("button", { name: /^Show all [\d,]+ (characters|lines)$/ }).click();
    await expect(body).toContainText(LONG_MARK);
    expect(memory.some((r) => r.url.pathname === "/v1/memory/e2e-mem-long" && r.method === "GET")).toBe(true);
    await axeClean(page, "memory-entry-long");
  });

  test("the entry: provenance in order, a JSON narrative as a Structured block, code with Copy, an https link with its host, identifiers and the command", async ({ page }) => {
    await page.goto("/memory/e2e-mem-tier");
    const title = page.getByRole("heading", { level: 1, name: "Pin reviewer agents to the high tier" });
    await expect(title).toBeVisible();
    const article = page.locator("article.entry");
    await expect(article.getByRole("term").filter({ hasText: /^(Kind|Created|Repo|Machine|Type)$/ })).toHaveText(["Kind", "Created", "Repo", "Machine", "Type"]);
    await expect(article.getByLabel("Code", { exact: true })).toContainText("opskit sync");
    await expect(article.getByRole("button", { name: "Copy code" })).toBeVisible();
    const open = article.getByRole("link", { name: /Open \(docs\.example\.com\)/ });
    await expect(open).toHaveAttribute("href", "https://docs.example.com/tiers");
    await expect(open).toHaveAttribute("rel", "noopener noreferrer");
    await expect(article.getByText("opskit memory show e2e-mem-tier --fleet")).toBeVisible();
    await article.getByText("Identifiers").click();
    await expect(article.getByRole("button", { name: "Copy origin id" })).toBeVisible();
    await axeClean(page, "memory-entry");

    await page.goto("/memory/e2e-mem-json");
    await expect(page.getByLabel("Structured narrative")).toContainText('"decision": "pin"');
    await page.goto("/memory/e2e-mem-nosuch");
    await expect(page.getByText("This entry no longer exists or you may not read it.")).toBeVisible();
  });

  test("a query the server refuses is shown with the server's words, kept in the box, and not retried", async ({ page }) => {
    const memory = requestsTo(page, "/v1/memory/search");
    await page.goto("/memory");
    const words = Array.from({ length: 40 }, (_, i) => `word${i}`).join(" ");
    const box = page.getByRole("searchbox", { name: "Search memory" });
    await box.fill(words);
    await box.press("Enter");
    const refused = page.getByTestId("memory-refused");
    await expect(refused).toContainText("The server did not accept this search.");
    await expect(refused).toContainText("more than 32 distinct words");
    await expect(refused.getByRole("button")).toHaveCount(0);
    await expect(box).toHaveValue(words);
    await page.waitForTimeout(500);
    expect(memory).toHaveLength(1);
    await axeClean(page, "memory-refused");
  });

  test("an empty query is refused in the field and never sent", async ({ page }) => {
    const memory = requestsTo(page, "/v1/memory/search");
    await page.goto("/memory");
    await page.getByRole("searchbox", { name: "Search memory" }).press("Enter");
    await expect(page.getByRole("alert")).toContainText("Enter a word or phrase to search for.");
    await expect(page.getByRole("searchbox", { name: "Search memory" })).toBeFocused();
    expect(memory).toEqual([]);
  });

  test("503 with Retry-After says when to retry, holds Retry, and does not hammer the server", async ({ page }) => {
    await page.route("**/v1/memory/search?*", (r) => r.fulfill({ status: 503, contentType: "application/json", headers: { "Retry-After": "30" }, body: JSON.stringify({ error: "too many searches at once", hint: "try again in a moment" }) }));
    const memory = requestsTo(page, "/v1/memory/search");
    await page.goto("/memory?q=tier");
    await expect(page.getByText("The server is busy.")).toBeVisible();
    await expect(page.getByText(/You can try again in (\d+) s\./)).toBeVisible();
    await expect(page.getByRole("button", { name: "Retry" })).toBeDisabled();
    await page.waitForTimeout(1500);
    expect(memory).toHaveLength(1);
    await axeClean(page, "memory-busy");
  });

  test("a hostile entry renders as inert text in the list and in the entry: no element, no script, no javascript: link, no bidi override; the CSP sees nothing", async ({ page }) => {
    const csp = await watchCsp(page);
    await page.goto("/memory?q=hostile");
    const row = results(page).first();
    await expect(row).toContainText('<img src=x onerror="window.__pwned=1">');
    await row.getByRole("link").click();
    await expect(page.locator("article.entry")).toContainText("javascript:alert(5)");
    const main = page.getByRole("main");
    await expect(main.locator("img, script, a[href^='javascript:'], a[href^='data:'], b")).toHaveCount(0);
    expect(await pwned(page)).toBeUndefined();
    const text = await main.innerText();
    expect(["\u202E", "\u200B"].filter((c) => text.includes(c))).toEqual([]);
    expect(await csp.violations()).toEqual([]);
    expect(csp.consoleErrors).toEqual([]);
    await axeClean(page, "memory-hostile");
  });

  test("keyboard only: Tab to the box, type, Enter, Tab to a result, arrows move, Enter opens it, Esc returns to the results", async ({ page }) => {
    await page.goto("/memory");
    const box = page.getByRole("searchbox", { name: "Search memory" });
    await tabTo(page, box);
    await page.keyboard.type("tier");
    await page.keyboard.press("Enter");
    await expect(results(page).first()).toBeVisible();
    const links = results(page).getByRole("link");
    expect(await links.count()).toBeGreaterThanOrEqual(2);
    await tabTo(page, links.first());
    await page.keyboard.press("ArrowDown");
    await expect(links.nth(1)).toBeFocused();
    await expect(links.first()).toHaveAttribute("tabindex", "-1");
    await page.keyboard.press("ArrowUp");
    await expect(links.first()).toBeFocused();
    await page.keyboard.press("Enter");
    await expect(page).toHaveURL(/\/memory\/e2e-mem-[a-z]+\?q=tier$/);
    await expect(page.locator("article.entry h1")).toBeFocused();
    await page.keyboard.press("Escape");
    await expect(page).toHaveURL(/\/memory\?q=tier$/);
    await expect(page.getByRole("heading", { level: 1, name: "Memory" })).toBeFocused();
  });
});

// ---- Bus -------------------------------------------------------------------

test.describe("Bus inbox", () => {
  test("pages through three pages with the server's cursor and a filter applied, one page per click, GETs only, focus on the first new row", async ({ page }) => {
    const csp = await watchCsp(page);
    const bus = requestsTo(page, "/v1/bus");
    const all = requestsTo(page, "/v1/");
    await page.goto("/bus?project=example-app&status=unread");
    await expect(busRows(page)).toHaveCount(50);
    await expect(page.getByTestId("bus-summary")).toContainText("50 unread of 50 loaded");
    await expect(page.getByText("Showing the newest 50.")).toBeVisible();
    expect(bus.filter((r) => r.url.pathname === "/v1/bus/messages")).toHaveLength(1); // not all pages up front
    await expect(busRows(page).first()).toContainText("Seeded message 120 for example-app"); // newest first
    await axeClean(page, "bus-list");

    const more = page.getByRole("button", { name: "Load older" });
    await more.click();
    await expect(busRows(page)).toHaveCount(100);
    await expect(page.getByRole("link", { name: "Seeded message 070 for example-app" }).first()).toBeFocused();
    await more.click();
    await expect(busRows(page)).toHaveCount(120);
    await expect(more).toHaveCount(0);
    await expect(page.getByText("That is every message these filters match.")).toBeVisible();
    await expect(page.getByTestId("bus-summary")).toContainText("120 unread of 120 loaded");

    const lists = bus.filter((r) => r.url.pathname === "/v1/bus/messages");
    expect(lists).toHaveLength(3);
    const cursors = lists.map((r) => r.url.searchParams.get("cursor"));
    expect(cursors[0]).toBeNull();
    expect(cursors[1]).toBeTruthy();
    expect(cursors[2]).toBeTruthy();
    expect(cursors[2]).not.toBe(cursors[1]);
    for (const r of lists) {
      expect([r.url.searchParams.get("to_project"), r.url.searchParams.get("status"), r.url.searchParams.get("limit")]).toEqual(["example-app", "unread", "50"]);
      expect(r.url.searchParams.has("offset")).toBe(false);
    }
    // BI-1: nothing but GETs left the page for the API, and nothing opened changes a message.
    expect(all.filter((r) => r.method !== "GET")).toEqual([]);
    await expect(page.getByRole("button", { name: /send|claim|complete|release|mark/i })).toHaveCount(0);
    expect(await csp.violations()).toEqual([]);
    expect(csp.consoleErrors).toEqual([]);
  });

  test("keyboard only: Tab to Load older, Enter loads the next page and focus lands on its first message", async ({ page }) => {
    await page.goto("/bus?project=example-app");
    await expect(busRows(page)).toHaveCount(50);
    const more = page.getByRole("button", { name: "Load older" });
    await tabTo(page, more, 200);
    await page.keyboard.press("Enter");
    await expect(busRows(page)).toHaveCount(100);
    await expect(page.getByRole("link", { name: "Seeded message 070 for example-app" }).first()).toBeFocused();
  });

  test("status filters: one of each status is shown with the right word, failure text and lease, and Include read applies only to Open and Unread", async ({ page }) => {
    await page.goto("/bus?project=status-app");
    await expect(busRows(page)).toHaveCount(2); // open = unread + in progress
    await expect(page.getByRole("table")).toContainText("Waiting job");
    await expect(page.getByRole("table")).toContainText("Running job");
    await expect(page.getByRole("table")).not.toContainText("Finished job");
    await page.getByRole("combobox", { name: "Status" }).selectOption("failed");
    await expect(page).toHaveURL(/status=failed/);
    await expect(busRows(page)).toHaveCount(1);
    await expect(busRows(page).first()).toContainText("Failed");
    await expect(busRows(page).first()).toContainText("boom: the disk was full");
    await expect(page.getByRole("checkbox", { name: "Include read" })).toBeDisabled();
    await page.getByRole("combobox", { name: "Status" }).selectOption("done");
    await expect(busRows(page).first()).toContainText("Done");
    await page.getByRole("combobox", { name: "Status" }).selectOption("all");
    await expect(busRows(page)).toHaveCount(4);
    await page.getByRole("combobox", { name: "Status" }).selectOption("in_progress");
    await expect(busRows(page).first()).toContainText("In progress"); // leased for 15 minutes: not expired
    await expect(busRows(page).first()).not.toContainText("Lease expired");
  });

  test("an empty list names its filters and offers to widen them; it never says the bus is empty", async ({ page }) => {
    await page.goto("/bus?project=no-such-project");
    const empty = page.getByTestId("bus-empty");
    await expect(empty).toContainText("No open messages · project no-such-project · read messages not included");
    await expect(empty).not.toContainText(/bus is empty/i);
    await empty.getByRole("button", { name: "Show all projects" }).click();
    await expect(busRows(page).first()).toBeVisible();
    await axeClean(page, "bus-filtered");
  });

  test("a message: header, inert body with code and an https link, lifecycle, the read-only notice, and opening it changes nothing", async ({ page }) => {
    const csp = await watchCsp(page);
    const all = requestsTo(page, "/v1/");
    await page.goto("/bus?project=hostile-app");
    await expect(busRows(page)).toHaveCount(1);
    await expect(page.getByText("Viewing here does not mark a message as read.")).toBeVisible();
    await busRows(page).first().getByRole("link").click();
    const article = page.locator("article.entry");
    await expect(article).toContainText('<img src=x onerror="window.__pwned=5">');
    await expect(page.getByTestId("bus-untrusted")).toContainText("written by another project or agent");
    await expect(article.getByLabel("Code", { exact: true })).toContainText("rm -rf ~");
    await expect(article.getByRole("link", { name: /Open \(docs\.example\.com\)/ })).toBeVisible();
    await expect(article.getByText("Nothing has acted on this message yet.")).toBeVisible();
    await expect(page.getByRole("main").locator("img, script, a[href^='javascript:'], b")).toHaveCount(0);
    expect(await pwned(page)).toBeUndefined();
    const text = await page.getByRole("main").innerText();
    expect(["\u202E", "\u200B"].filter((c) => text.includes(c))).toEqual([]);
    expect(all.filter((r) => r.method !== "GET")).toEqual([]);
    await axeClean(page, "bus-detail");
    // Opening it changed nothing server-side: it is still unread and not marked read.
    const again = (await (await page.request.get("/v1/bus/messages?to_project=hostile-app&include_read=true")).json()) as { messages: BusEnvelope[] };
    expect(again.messages[0]!.status).toBe("unread");
    expect(again.messages[0]!.read_at).toBeUndefined();
    await page.keyboard.press("Escape");
    await expect(page).toHaveURL(/\/bus\?project=hostile-app$/);
    expect(await csp.violations()).toEqual([]);
    expect(csp.consoleErrors).toEqual([]);
  });

  test("a missing or purged message says so", async ({ page }) => {
    await page.goto("/bus/e2e-no-such-message");
    await expect(page.getByText("Message not found or already purged.")).toBeVisible();
    await axeClean(page, "bus-missing");
  });

  test("a bus wake refetches through the normal route: a message sent by another machine appears, marked New, without a reload", async ({ page }) => {
    const bus = requestsTo(page, "/v1/bus/messages");
    await page.goto("/bus?project=wake-app");
    await expect(busRows(page)).toHaveCount(1);
    await expect(page.locator(".live-indicator .live-word__now")).toHaveText("Live", { timeout: 10_000 });
    await page.evaluate(() => ((window as unknown as { __loaded: number }).__loaded = 1));
    const before = bus.length;
    await post("/v1/bus/messages", [message(2, "wake-app", { subject: "Arrived after the page loaded" })]);
    await expect(busRows(page)).toHaveCount(2, { timeout: 10_000 });
    const fresh = busRows(page).first();
    await expect(fresh).toContainText("Arrived after the page loaded");
    await expect(fresh).toContainText("New");
    await expect(busRows(page).nth(1)).not.toContainText("New");
    expect(bus.length).toBeGreaterThan(before); // a refetch went through the list route
    expect(bus.slice(before).every((r) => r.method === "GET")).toBe(true);
    expect(await page.evaluate(() => (window as unknown as { __loaded?: number }).__loaded)).toBe(1); // no reload
  });
});
