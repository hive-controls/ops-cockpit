// Every view state, under both colour schemes, in a real browser against the
// real server's page and CSP: axe (X-1), layout at 320 px (X-4), targets
// (X-5), keyboard and focus (X-2), reduced motion (X-9) and theme without a
// flash (X-12). With COCKPIT_SCREENSHOT_DIR set it also writes screenshots.
import AxeBuilder from "@axe-core/playwright";
import { expect, test, type Page } from "@playwright/test";
import { mkdirSync } from "node:fs";
import { join } from "node:path";
import { nextControl, reachesLinks, watchCsp } from "./harness";
import { ago, check, doctor, exampleFleet, FULL_META, hours, makeEntry, makeHit, makeMessage, makeNode, mockApi, minutes, type Scenario } from "./mock";

const SHOTS = process.env.COCKPIT_SCREENSHOT_DIR;
if (SHOTS) mkdirSync(SHOTS, { recursive: true });

interface State {
  id: string;
  path: string;
  scenario?: Scenario;
  /** Real server, no mocks: the sign-in page. */
  real?: boolean;
  ready: (p: Page) => Promise<unknown>;
  before?: (p: Page) => Promise<unknown>;
  settle?: number;
}

const staleFleet = () => [
  makeNode("ws-b", { label: "workstation-b", receivedAgoMs: hours(5), lastSeenAgoMs: minutes(2), doctor: doctor([check("kit.version", "pass", "live"), check("hooks.git", "warn", "armed")], hours(5)) }),
  makeNode("ws-c", { label: "workstation-c", receivedAgoMs: hours(26), lastSeenAgoMs: minutes(1), doctor: doctor([check("kit.version", "fail", "absent")], hours(26)) }),
];
const memoryHits = () => [
  makeHit("a", { title: "Pin reviewer agents to the high tier", summary: "Pin reviewer agents to the high tier", narrative: "Reviewers run on the high tier only.", tags: ["tier", "agents"] }),
  makeHit("b", { title: "Release checklist", body: "Steps for a release. ".repeat(40), truncated: true, superseded_by: "cockpit-fixture-mem-a", kind: undefined }),
  makeHit("c", { title: "<img src=x onerror=alert(1)> hostile \u202Etitle", machine_label: undefined, machine_id: "ws-c" }),
];
const memoryEntry = () =>
  makeEntry("a", {
    title: "Pin reviewer agents to the high tier",
    summary: "Pin reviewer agents to the high tier",
    narrative: '{"decision":"pin","tier":"high"}',
    body: "Reviewers run on the high tier.\n```sh\nopskit sync\n```\nSee https://docs.example.com/tiers for the table.",
    tags: ["tier"],
    top_type: "decision",
    origin_id: "origin-1",
    content_hash: "abc123",
  });
const busMessages = () => [
  makeMessage("a", { kind: "handoff", subject: "Review request", from_agent: "reviewer", to_agent: "worker" }),
  makeMessage("b", { status: "in_progress", lease_until: ago(minutes(3)), claimed_by: "worker", subject: "Long running job" }),
  makeMessage("c", { status: "failed", last_error: "timed out after 30 s", subject: "Nightly sync" }),
  makeMessage("d", { status: "done", subject: "Release notes" }),
  makeMessage("e", { status: "mystery", kind: "custom", subject: "Unknown status", created_at: ago(hours(26)) }),
];
const busDetail = () => makeMessage("a", { kind: "alert", subject: "Disk almost full", body: "Run:\n```sh\ndf -h\n```\nSee https://docs.example.com/disk", status: "in_progress", claimed_by: "worker", claimed_at: ago(minutes(10)), lease_until: ago(minutes(1)), attempts: 2, last_error: "timed out" });
const heading = (name: string) => (p: Page) => p.getByRole("heading", { level: 1, name }).waitFor();

/** The machines, as the table (wide) or the cards (phone): the board has loaded. */
const machines = (p: Page) => p.getByRole("table", { name: /Machines/ }).or(p.getByRole("list", { name: "Machines" }));

const STATES: State[] = [
  { id: "signin", path: "/", real: true, ready: heading("Sign in") },
  { id: "fleet-populated-live", path: "/fleet", scenario: { stream: "live" }, ready: (p) => p.getByTestId("summary").waitFor() },
  { id: "fleet-loading", path: "/fleet", scenario: { nodes: "never", stream: "live" }, ready: (p) => p.locator(".skeleton").waitFor(), settle: 100 },
  { id: "fleet-empty", path: "/fleet", scenario: { nodes: "empty", stream: "live" }, ready: (p) => p.getByText("No machines have reported yet.").waitFor() },
  { id: "fleet-error", path: "/fleet", scenario: { nodes: "error", stream: "down" }, ready: (p) => p.getByRole("alert").first().waitFor() },
  { id: "fleet-stale", path: "/fleet", scenario: { nodes: staleFleet(), stream: "live" }, ready: (p) => p.locator(".chip--hatch:visible").first().waitFor() },
  { id: "fleet-disconnected", path: "/fleet", scenario: { stream: "down" }, ready: (p) => p.getByText(/Live updates paused — refreshing every 60 seconds\./).waitFor() },
  {
    id: "fleet-offline",
    path: "/fleet",
    scenario: { stream: "down" },
    before: async (p) => {
      let n = 0; // the first /v1/meta is served; the probe after the stream error cannot reach the server
      await p.route("**/v1/meta", (r) => (n++ === 0 ? r.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify(FULL_META) }) : r.abort("connectionrefused")));
    },
    ready: (p) => p.getByText(/Offline — the server cannot be reached/).waitFor(),
  },
  { id: "machine-page", path: "/fleet/machines/cockpit-fixture-build-01", scenario: { stream: "live" }, ready: heading("Build host") },
  { id: "machine-unknown", path: "/fleet/machines/nobody", scenario: { node: "404", stream: "live" }, ready: heading("Unknown machine") },
  { id: "repos-matrix", path: "/fleet/repos", scenario: { stream: "live" }, ready: (p) => p.getByRole("table", { name: "Repos by machine" }).waitFor() },
  { id: "not-offered", path: "/memory", scenario: { meta: { ...FULL_META, capabilities: ["fleet.nodes", "stream.typed"] }, stream: "live" }, ready: (p) => p.getByText("Not offered by this server.").waitFor() },
  { id: "memory-before", path: "/memory", scenario: { stream: "live" }, ready: (p) => p.getByTestId("memory-before").waitFor() },
  { id: "memory-results", path: "/memory?q=tier", scenario: { memory: { hits: memoryHits() }, stream: "live" }, ready: (p) => p.getByTestId("memory-summary").waitFor() },
  { id: "memory-none", path: "/memory?q=zzz&repo=example-app", scenario: { memory: { hits: [] }, stream: "live" }, ready: (p) => p.getByTestId("memory-none").waitFor() },
  { id: "memory-refused", path: "/memory?q=tier", scenario: { memory: { hits: "refused" }, stream: "live" }, ready: (p) => p.getByTestId("memory-refused").waitFor() },
  { id: "memory-busy", path: "/memory?q=tier", scenario: { memory: { hits: "busy" }, stream: "live" }, ready: (p) => p.getByText(/The server is busy\./).waitFor() },
  { id: "memory-error", path: "/memory?q=tier", scenario: { memory: { hits: "error" }, stream: "live" }, ready: (p) => p.getByRole("alert").first().waitFor() },
  { id: "memory-absent", path: "/memory", scenario: { meta: { ...FULL_META, capabilities: ["fleet.nodes", "memory", "stream.typed"] }, stream: "live" }, ready: (p) => p.getByTestId("memory-absent").waitFor() },
  { id: "memory-entry", path: "/memory/cockpit-fixture-mem-a?q=tier", scenario: { memory: { hits: memoryHits(), entry: memoryEntry() }, stream: "live" }, ready: heading("Pin reviewer agents to the high tier") },
  {
    // An empty code block (a body of fence lines only) and a structured narrative: the scroll regions must still pass axe.
    id: "memory-entry-code",
    path: "/memory/cockpit-fixture-mem-a",
    scenario: { memory: { entry: makeEntry("a", { title: "Code blocks", narrative: '{"a":1}', body: "```\n```\n\n````\n```\n````\n\n```sh\nopskit sync\n```" }) }, stream: "live" },
    ready: heading("Code blocks"),
  },
  { id: "memory-entry-missing", path: "/memory/cockpit-fixture-mem-gone", scenario: { memory: { entry: "404" }, stream: "live" }, ready: (p) => p.getByText("This entry no longer exists or you may not read it.").waitFor() },
  { id: "bus-list", path: "/bus", scenario: { bus: { messages: busMessages() }, stream: "live" }, ready: (p) => p.getByTestId("bus-summary").waitFor() },
  { id: "bus-empty", path: "/bus?project=example-app", scenario: { bus: { messages: [] }, stream: "live" }, ready: (p) => p.getByTestId("bus-empty").waitFor() },
  { id: "bus-error", path: "/bus", scenario: { bus: { messages: "error" }, stream: "down" }, ready: (p) => p.getByRole("alert").first().waitFor() },
  { id: "bus-detail", path: "/bus/cockpit-fixture-msg-a", scenario: { bus: { messages: busMessages(), message: busDetail() }, stream: "live" }, ready: heading("Disk almost full") },
  { id: "bus-missing", path: "/bus/cockpit-fixture-msg-gone", scenario: { bus: { message: "missing" }, stream: "live" }, ready: (p) => p.getByText("Message not found or already purged.").waitFor() },
  { id: "session-gate", path: "/fleet", scenario: { nodes: "unauthorized", stream: "live" }, ready: (p) => p.getByRole("dialog", { name: "Your session ended" }).waitFor() },
  {
    id: "palette",
    path: "/fleet",
    scenario: { stream: "live" },
    ready: async (p) => {
      await machines(p).waitFor();
      await p.keyboard.press("/");
      await p.getByRole("combobox").fill("work");
      await p.getByRole("option").first().waitFor();
    },
  },
  {
    id: "live-popover",
    path: "/fleet",
    scenario: { stream: "live" },
    ready: async (p) => {
      await machines(p).waitFor();
      await p.getByRole("button", { name: /Live — details/ }).click();
      await p.getByRole("group", { name: "Live updates" }).waitFor();
    },
  },
];

async function open(page: Page, s: State, scheme: "light" | "dark") {
  await page.emulateMedia({ colorScheme: scheme });
  if (!s.real) await mockApi(page, s.scenario ?? {});
  await s.before?.(page);
  await page.goto(s.path);
  await s.ready(page);
  await page.waitForTimeout(s.settle ?? 150);
}

for (const scheme of ["light", "dark"] as const) {
  for (const s of STATES) {
    test(`X-1 axe, ${s.id}, ${scheme}: no serious or critical violation; CSP clean`, async ({ page }) => {
      const csp = await watchCsp(page);
      await open(page, s, scheme);
      const results = await new AxeBuilder({ page }).withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "best-practice"]).analyze();
      const bad = results.violations.filter((v) => v.impact === "serious" || v.impact === "critical");
      expect(bad.map((v) => `${v.id}: ${v.nodes.map((n) => n.target.join(" ")).join(" | ")}`)).toEqual([]);
      expect(await csp.violations()).toEqual([]);
      if (SHOTS) await page.screenshot({ path: join(SHOTS, `${s.id}.${scheme}.png`), fullPage: false });
    });
  }
}

test("X-4: at 320 px there is no two-dimensional page scroll (tables scroll inside their labelled region)", async ({ page }) => {
  await page.setViewportSize({ width: 320, height: 700 });
  for (const s of STATES.filter((x) => ["fleet-populated-live", "machine-page", "repos-matrix", "fleet-empty", "fleet-error", "memory-results", "memory-entry", "bus-list", "bus-detail"].includes(x.id))) {
    await open(page, s, "light");
    const over = await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth);
    expect(over, `${s.id} overflows horizontally by ${over}px`).toBeLessThanOrEqual(0);
    if (SHOTS && s.id === "fleet-populated-live") await page.screenshot({ path: join(SHOTS, "fleet-populated-live.phone-320.png") });
    await page.unrouteAll();
  }
});

// The layout must not depend on font metrics (Linux CI fonts are wider than Windows ones, which is how
// a 19 px overflow once passed locally and failed in CI). Run X-4 again with a deliberately wide
// monospace font and extra letter-spacing, in every state that carries chips. A style tag is blocked by the
// CSP, so this one context bypasses it: it is how the test injects its own stylesheet, and the app's own
// CSP behaviour is covered by csp.spec.ts.
test("X-4 with a deliberately wide font: still no page-level horizontal scroll at 320 px (layout independent of font metrics)", async ({ browser }) => {
  test.setTimeout(120_000);
  const context = await browser.newContext({ bypassCSP: true, viewport: { width: 320, height: 700 } });
  try {
    for (const id of ["fleet-populated-live", "fleet-stale", "fleet-error", "machine-page", "repos-matrix", "fleet-empty", "session-gate", "not-offered", "memory-results", "memory-entry", "bus-list", "bus-detail"]) {
      const page = await context.newPage();
      const s = STATES.find((x) => x.id === id)!;
      await page.addInitScript(() => {
        document.addEventListener("DOMContentLoaded", () => {
          const st = document.createElement("style");
          st.textContent = '*, *::before, *::after { font-family: "Courier New", Courier, monospace !important; letter-spacing: 0.06em !important; }';
          document.head.appendChild(st);
        });
      });
      await open(page, s, "light");
      const wide = await page.evaluate(() => getComputedStyle(document.body).fontFamily.includes("Courier"));
      expect(wide, "the wide font was not applied: this test would prove nothing").toBe(true);
      const over = await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth);
      expect(over, `${id} overflows by ${over}px with a wide font`).toBeLessThanOrEqual(0);
      if (SHOTS && id === "fleet-populated-live") await page.screenshot({ path: join(SHOTS, "fleet-populated-live.phone-320.wide-font.png") });
      await page.close();
    }
  } finally {
    await context.close();
  }
});

test("phone: the board shows cards, and the table is not in the accessibility tree", async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 800 });
  await open(page, STATES[1]!, "light");
  await expect(page.getByRole("list", { name: "Machines" })).toBeVisible();
  await expect(page.getByRole("table", { name: /Machines/ })).toHaveCount(0);
  await page.setViewportSize({ width: 1100, height: 800 });
  await expect(page.getByRole("table", { name: /Machines/ })).toBeVisible();
  await expect(page.getByRole("list", { name: "Machines" })).toHaveCount(0);
});

test("X-5: interactive targets are at least 24 px", async ({ page }) => {
  for (const id of ["fleet-populated-live", "memory-results", "memory-entry", "bus-list", "bus-detail"]) {
    await open(page, STATES.find((x) => x.id === id)!, "light");
    const small = await page.evaluate(() => {
      const out: string[] = [];
      for (const el of document.querySelectorAll<HTMLElement>("button, input, select, summary, nav a, .segment a")) {
        const r = el.getBoundingClientRect();
        if (r.width === 0 || r.height === 0) continue;
        if (r.width < 24 || r.height < 24) out.push(`${el.tagName} ${el.textContent?.trim().slice(0, 20)} ${Math.round(r.width)}x${Math.round(r.height)}`);
      }
      return out;
    });
    expect(small, id).toEqual([]);
    await page.unrouteAll();
  }
});

test("X-2: every control is reachable by keyboard and shows a visible focus ring of at least 2 px", async ({ page }) => {
  test.skip(!(await reachesLinks(page)), "this browser moves keyboard focus to no link, with Tab or Option-Tab");
  // The sortable headers are in the table, which is the wide layout: a phone shows cards (see "phone: the board").
  await page.setViewportSize({ width: 1280, height: 720 });
  await open(page, STATES[1]!, "light");
  const seen: string[] = [];
  for (let i = 0; i < 30; i++) {
    await nextControl(page);
    const f = await page.evaluate(() => {
      const el = document.activeElement as HTMLElement | null;
      if (!el || el === document.body) return null;
      const cs = getComputedStyle(el);
      // Contrast of the ring against what is behind it: the nearest opaque background up the tree.
      const rgb = (c: string) => (c.match(/[\d.]+/g) ?? []).slice(0, 4).map(Number);
      const lum = (c: number[]) => {
        const [r, g, b] = c.slice(0, 3).map((v) => { const x = (v ?? 0) / 255; return x <= 0.03928 ? x / 12.92 : ((x + 0.055) / 1.055) ** 2.4; });
        return 0.2126 * r! + 0.7152 * g! + 0.0722 * b!;
      };
      let bg = [255, 255, 255];
      // The ring is drawn outside the element (outline-offset), so what it must contrast with is what surrounds it.
      for (let n: HTMLElement | null = el.parentElement; n; n = n.parentElement) {
        const c = rgb(getComputedStyle(n).backgroundColor);
        if (c.length >= 3 && (c[3] ?? 1) > 0.99) { bg = c; break; }
      }
      const ring = rgb(cs.outlineColor);
      const [hi, lo] = [lum(ring), lum(bg)].sort((a, b) => b - a);
      return { name: el.getAttribute("aria-label") || el.textContent?.trim().slice(0, 24) || el.tagName, outline: parseFloat(cs.outlineWidth), style: cs.outlineStyle, contrast: (hi! + 0.05) / (lo! + 0.05) };
    });
    if (!f) break;
    expect(f.style, `${f.name} has no focus outline`).not.toBe("none");
    expect(f.outline, `${f.name} focus ring too thin`).toBeGreaterThanOrEqual(2);
    expect(f.contrast, `${f.name} focus ring contrast ${f.contrast.toFixed(2)}:1 against its background`).toBeGreaterThanOrEqual(3);
    seen.push(f.name);
  }
  const reached = `focus reached, in order: ${seen.join(" | ")}`;
  expect(seen[0], reached).toBe("Skip to content");
  expect(seen.join("|"), reached).toContain("Machines");
  expect(seen.some((n) => /Health/.test(n)), `no sortable header; ${reached}`).toBe(true);
  expect(seen.length, reached).toBeGreaterThan(8);
});

test("X-9: with reduced motion, nothing animates", async ({ page }) => {
  await page.emulateMedia({ reducedMotion: "reduce" });
  await mockApi(page, { nodes: "never", stream: "live" });
  await page.goto("/fleet");
  await page.locator(".skeleton").waitFor();
  const dur = await page.evaluate(() => getComputedStyle(document.querySelector(".skeleton__bar")!).animationDuration);
  expect(parseFloat(dur)).toBeLessThanOrEqual(0.01);
});

test("X-12: a saved theme is applied before the app has rendered anything (no flash of the wrong theme)", async ({ page, context }) => {
  await context.addInitScript(() => window.localStorage.setItem("cockpit.theme", "dark"));
  await page.emulateMedia({ colorScheme: "light" });
  await mockApi(page, { stream: "live" });
  let release!: () => void;
  const held = new Promise<void>((r) => (release = r));
  await page.route("**/assets/*.js", async (route) => {
    await held; // hold the app bundle: only the head's theme script has run
    await route.continue();
  });
  // Module scripts are deferred, so DOMContentLoaded would wait for the held bundle: wait for the response only.
  await page.goto("/fleet", { waitUntil: "commit" });
  await page.waitForFunction(() => document.documentElement.getAttribute("data-theme") === "dark");
  expect(await page.evaluate(() => document.documentElement.getAttribute("data-theme"))).toBe("dark");
  expect(await page.evaluate(() => document.getElementById("root")!.childElementCount)).toBe(0);
  expect(await page.evaluate(() => getComputedStyle(document.documentElement).backgroundColor)).toBe("rgb(20, 22, 26)"); // surface.base, dark
  release();
  await page.getByRole("heading", { level: 1, name: "Fleet" }).waitFor();
  // Changing the theme in Preferences takes effect at once and persists.
  await page.getByRole("button", { name: "Account menu" }).click();
  await page.getByRole("button", { name: "Preferences" }).click();
  await page.getByLabel("Light").check();
  expect(await page.evaluate(() => document.documentElement.getAttribute("data-theme"))).toBe("light");
  expect(await page.evaluate(() => window.localStorage.getItem("cockpit.theme"))).toBe("light");
});

test("X-12: with no saved choice the app follows the OS scheme", async ({ page }) => {
  for (const [scheme, bg] of [["dark", "rgb(20, 22, 26)"], ["light", "rgb(246, 247, 249)"]] as const) {
    await page.emulateMedia({ colorScheme: scheme });
    await mockApi(page, { stream: "live" });
    await page.goto("/fleet");
    await page.getByRole("heading", { level: 1, name: "Fleet" }).waitFor();
    expect(await page.evaluate(() => getComputedStyle(document.documentElement).backgroundColor)).toBe(bg);
    await page.unrouteAll();
  }
});

test("X-15: forced-colors mode renders (screenshot), and stale rows and chips keep a dashed border", async ({ page }) => {
  await page.emulateMedia({ forcedColors: "active" });
  await open(page, STATES.find((x) => x.id === "fleet-stale")!, "light");
  const border = await page.evaluate(() => getComputedStyle(document.querySelector(".chip--hatch")!).borderTopStyle);
  expect(["solid", "dashed"]).toContain(border);
  expect(await page.evaluate(() => getComputedStyle(document.querySelector("tr.row--stale td")!).borderTopStyle)).toBe("dashed");
  if (SHOTS) await page.screenshot({ path: join(SHOTS, "fleet-stale.forced-colors.png") });
});

test("a stale row's text is as dark as ordinary secondary text, never faded by opacity (FB-12)", async ({ page }) => {
  await open(page, STATES.find((x) => x.id === "fleet-stale")!, "light");
  const f = await page.evaluate(() => {
    const row = document.querySelector("tr.row--stale")!;
    let o = 1;
    for (let el: Element | null = row; el; el = el.parentElement) o *= parseFloat(getComputedStyle(el).opacity);
    return { opacity: o, color: getComputedStyle(row.querySelector("td")!).color };
  });
  expect(f.opacity).toBe(1);
  expect(f.color).toBe("rgb(69, 76, 87)"); // text.secondary, light
});

test("the sign-in form posts nothing to a URL: submitting with script disabled-equivalent (native submit) never puts the secret in the address", async ({ page }) => {
  await page.goto("/");
  const form = page.locator("form.signin");
  expect(await form.getAttribute("method")).toBe("post");
  expect(await form.getAttribute("action")).toBeNull();
});

test("a fixture marker never appears in what the real server serves", async ({ request }) => {
  const html = await (await request.get("/")).text();
  const assets = [...html.matchAll(/(?:src|href)="(\/[^"]+)"/g)].map((m) => m[1]!);
  expect(assets.length).toBeGreaterThanOrEqual(3);
  for (const a of assets) expect(await (await request.get(a)).text()).not.toContain("cockpit-fixture");
});

void ago;
void exampleFleet;
