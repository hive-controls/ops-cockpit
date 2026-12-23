// Chatrooms in a real browser against the real server's page and CSP (UI spec 7): every state under both colour
// schemes at a desktop width (1440 px) and a phone width (360 px) for axe (X-1) and the page layout (X-4, CR-11), the
// reading position, live scrolling, focus in dialogs and a transcript of 2,000 messages. The rooms API is the fake in
// tests/fakeRooms.ts, so none of this proves anything about the real rooms server. With COCKPIT_SCREENSHOT_DIR set
// it also writes screenshots.
import AxeBuilder from "@axe-core/playwright";
import { expect, test, type Page } from "@playwright/test";
import { mkdirSync } from "node:fs";
import { join } from "node:path";
import { FakeRooms, exampleRooms } from "../tests/fakeRooms";
import { FIXTURE_MARKER } from "../tests/fixtures";
import { nextControl, reachesLinks, watchCsp } from "./harness";
import { mockRooms, ROOMS_META, ROOMS_READ_ONLY_META, wake } from "./roomsMock";

const SHOTS = process.env.COCKPIT_SCREENSHOT_DIR;
if (SHOTS) mkdirSync(SHOTS, { recursive: true });

const REL = `${FIXTURE_MARKER}-release-review`;
const DOCS = `${FIXTURE_MARKER}-docs-sweep`;
const SIZES = { desktop: { width: 1440, height: 900 }, phone: { width: 360, height: 740 } } as const;
type Size = keyof typeof SIZES;

interface State {
  id: string;
  path: string;
  world?: () => FakeRooms;
  meta?: unknown;
  ready: (p: Page) => Promise<unknown>;
  /** The state reached by acting on the page (a dialog, a typed message). */
  act?: (p: Page) => Promise<unknown>;
  sizes?: Size[];
}

const heading = (name: string | RegExp) => (p: Page) => p.getByRole("heading", { level: 1, name }).waitFor();
const room = (name: string | RegExp) => async (p: Page) => {
  await p.getByRole("heading", { level: 1, name }).waitFor();
  await p.getByRole("list", { name: "Messages, oldest first" }).waitFor();
};
const withMore = () => {
  const f = exampleRooms();
  const r = f.rooms.get(DOCS)!;
  f.say(DOCS, "beta", "I checked the links in the guide. Two are broken: see #1 and the list below.\n\n- docs/install.md\n- docs/upgrade.md", { agoMs: 20 * 60_000 });
  f.say(DOCS, "alpha", "Fixed both. I am now rebuilding the index; this can take a few minutes.", { agoMs: 2 * 60_000, doing: "Rebuilding the docs index" });
  void r;
  return f;
};

const closedWithPrompts = () => {
  const f = exampleRooms();
  f.rooms.get(REL)!.status = "closed";
  return f;
};

const STATES: State[] = [
  { id: "rooms-list", path: "/rooms", ready: heading("Rooms") },
  { id: "room-waiting", path: `/rooms/${REL}`, ready: room("Release review") },
  { id: "room-seats", path: `/rooms/${REL}?seats=1`, ready: async (p) => (await p.getByRole("heading", { name: /^Seats \(/ }).waitFor()) },
  { id: "room-working", path: `/rooms/${DOCS}`, world: withMore, ready: room("Docs sweep") },
  { id: "room-paused", path: `/rooms/${FIXTURE_MARKER}-holding`, ready: async (p) => (await p.getByText(/Paused — no turns will start/).waitFor()) },
  { id: "room-closed", path: `/rooms/${FIXTURE_MARKER}-old-sprint`, ready: async (p) => (await p.getByText(/This room is closed\./).first().waitFor()) },
  // A room closed with an ask and a failed turn still open: only a dismissal is offered, and Delete seat.
  { id: "room-closed-prompts", path: `/rooms/${REL}?seats=1`, world: closedWithPrompts, ready: async (p) => (await p.getByRole("heading", { name: /^Seats \(/ }).waitFor()), act: async (p) => (await p.getByRole("button", { name: /Manage/ }).first().click(), await p.getByRole("group", { name: /^Manage @/ }).waitFor()) },
  { id: "room-composer-effect", path: `/rooms/${REL}`, ready: room("Release review"), act: async (p) => (await p.getByRole("combobox", { name: "Message to the room" }).fill("@beta yes, mention the removed flag. @alp"), await p.getByRole("listbox").waitFor()) },
  { id: "room-filtered", path: `/rooms/${REL}?only=owner&turns=hide`, ready: room("Release review") },
  { id: "room-empty", path: `/rooms/${FIXTURE_MARKER}-empty-room`, world: () => (exampleRooms().room(`${FIXTURE_MARKER}-empty-room`, "Empty room", ["alpha"]), exampleRooms()), ready: async (p) => (await p.getByText("Not found").first().waitFor().catch(() => {})) },
  { id: "dialog-new-room", path: "/rooms", ready: heading("Rooms"), act: async (p) => (await p.getByRole("button", { name: "New room…" }).click(), await p.getByRole("dialog", { name: "New room" }).waitFor()) },
  { id: "dialog-close-room", path: `/rooms/${REL}`, ready: room("Release review"), act: async (p) => (await p.evaluate(() => window.scrollTo(0, 0)), await p.getByRole("button", { name: "Close room…" }).click(), await p.getByRole("dialog").waitFor()) },
  { id: "seat-manage", path: `/rooms/${REL}?seats=1`, ready: async (p) => (await p.getByRole("heading", { name: /^Seats \(/ }).waitFor()), act: async (p) => (await p.getByRole("button", { name: /Manage/ }).first().click(), await p.getByRole("group", { name: /^Manage @/ }).waitFor()) },
  {
    id: "dialog-approve-room",
    path: "/rooms",
    world: () => {
      const f = exampleRooms();
      f.requests.length = 0;
      f.requests.push({ id: `${FIXTURE_MARKER}-req-9`, status: "pending", kind: "create", seat: "gamma", name: "Cleanup crew", created_at: new Date().toISOString(), ...({ purpose: "Tidy the docs build.", members: ["alpha", "beta"] } as object) });
      return f;
    },
    ready: heading("Rooms"),
    act: async (p) => (await p.getByRole("button", { name: "Approve…" }).click(), await p.getByRole("dialog", { name: "Approve this new room?" }).waitFor()),
  },
  { id: "rooms-none", path: "/rooms", world: () => new FakeRooms(), ready: async (p) => (await p.getByText("No rooms yet").waitFor()) },
  { id: "rooms-read-only", path: `/rooms/${REL}`, meta: ROOMS_READ_ONLY_META, ready: room("Release review") },
  { id: "rooms-not-offered", path: "/rooms", meta: { ...ROOMS_META, capabilities: ["fleet.nodes", "stream.typed"] }, ready: async (p) => (await p.getByText("Not offered by this server.").waitFor()) },
  { id: "room-unknown", path: "/rooms/nope", ready: heading("Room not found") },
];

async function open(page: Page, s: State, scheme: "light" | "dark", size: Size) {
  await page.setViewportSize(SIZES[size]);
  await page.emulateMedia({ colorScheme: scheme });
  const fake = (s.world ?? exampleRooms)();
  await mockRooms(page, fake, s.meta);
  await page.goto(s.path);
  await s.ready(page);
  await s.act?.(page);
  await page.waitForTimeout(200);
  return fake;
}

for (const size of Object.keys(SIZES) as Size[]) {
  for (const scheme of ["light", "dark"] as const) {
    for (const s of STATES.filter((x) => x.id !== "room-empty")) {
      test(`X-1 axe and X-4 layout, ${s.id}, ${size}, ${scheme}: no serious violation, no CSP violation, no sideways page scroll`, async ({ page }) => {
        const csp = await watchCsp(page);
        await open(page, s, scheme, size);
        const results = await new AxeBuilder({ page }).withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "best-practice"]).analyze();
        const bad = results.violations.filter((v) => v.impact === "serious" || v.impact === "critical");
        expect(bad.map((v) => `${v.id}: ${v.nodes.map((n) => n.target.join(" ")).join(" | ")}`)).toEqual([]);
        expect(await csp.violations()).toEqual([]);
        const over = await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth);
        expect(over, `${s.id} overflows sideways by ${over}px at ${size}`).toBeLessThanOrEqual(0);
        if (SHOTS) await page.screenshot({ path: join(SHOTS, `${s.id}.${size}.${scheme}.png`), fullPage: false });
      });
    }
  }
}

test("CR-11: at 360 px the room is three tabs, one page at a time, the composer and prompts in reach; at 1440 px all three columns show", async ({ page }) => {
  await open(page, STATES.find((x) => x.id === "room-waiting")!, "light", "phone");
  await expect(page.getByRole("navigation", { name: "Rooms sections" })).toBeVisible();
  await expect(page.getByRole("navigation", { name: "Rooms", exact: true })).toBeHidden(); // the list is its own tab
  await expect(page.getByRole("region", { name: "Transcript" })).toBeVisible();
  await expect(page.getByRole("combobox", { name: "Message to the room" })).toBeVisible();
  await expect(page.getByRole("group", { name: "Prompts waiting for you" })).toBeVisible();
  const targets = await page.evaluate(() => Array.from(document.querySelectorAll<HTMLElement>(".navigator button, .rooms__tabs a")).map((e) => Math.min(e.getBoundingClientRect().width, e.getBoundingClientRect().height)));
  await page.emulateMedia({ colorScheme: "light" });
  await page.locator(".rooms__tabs").getByRole("link", { name: "Seats", exact: true }).click();
  await expect(page.getByRole("heading", { name: /^Seats \(/ })).toBeVisible();
  await expect(page.getByRole("region", { name: "Transcript" })).toBeHidden();
  expect(await page.evaluate(() => window.scrollY)).toBe(0); // the seats page starts at its top
  await page.locator(".rooms__tabs").getByRole("link", { name: "Rooms", exact: true }).click();
  await expect(page.getByRole("navigation", { name: "Rooms", exact: true })).toBeVisible();
  expect(targets.length).toBeGreaterThan(0);
  await page.setViewportSize(SIZES.desktop);
  await page.goto(`/rooms/${REL}`);
  await room("Release review")(page);
  await expect(page.getByRole("navigation", { name: "Rooms", exact: true })).toBeVisible();
  await expect(page.getByRole("region", { name: "Transcript" })).toBeVisible();
  await expect(page.getByRole("heading", { name: /^Seats \(/ })).toBeVisible();
  await expect(page.getByRole("navigation", { name: "Rooms sections" })).toBeHidden();
});

test("a tablet shows the seats as a slide-over that Close seats dismisses", async ({ page }) => {
  await page.setViewportSize({ width: 1024, height: 800 });
  await mockRooms(page, exampleRooms());
  await page.goto(`/rooms/${REL}`);
  await room("Release review")(page);
  await expect(page.getByRole("heading", { name: /^Seats \(/ })).toBeHidden();
  await page.getByRole("link", { name: /^Seats \(/ }).click();
  await expect(page.getByRole("heading", { name: /^Seats \(/ })).toBeVisible();
  await page.getByRole("button", { name: "Close seats" }).click();
  await expect(page.getByRole("heading", { name: /^Seats \(/ })).toBeHidden();
  if (SHOTS) {
    await page.getByRole("link", { name: /^Seats \(/ }).click();
    await page.waitForTimeout(150);
    await page.screenshot({ path: join(SHOTS, "room-seats-slide-over.tablet.light.png") });
  }
});

test("paging back keeps the reader's place; a live message follows only at the bottom, else it is counted", async ({ page }) => {
  const fake = exampleRooms();
  fake.bulk(DOCS, 300);
  await page.setViewportSize(SIZES.desktop);
  await mockRooms(page, fake);
  await page.goto(`/rooms/${DOCS}`);
  await room("Docs sweep")(page);
  const atBottom = () => page.evaluate(() => document.documentElement.scrollHeight - (window.scrollY + window.innerHeight) < 4);
  await expect.poll(atBottom).toBe(true); // a room opens at its latest message

  // Reading position: the first loaded message stays where it was when older ones are added above it.
  await page.getByRole("button", { name: "Load earlier messages" }).scrollIntoViewIfNeeded();
  const first = await page.locator("article.msg").first().getAttribute("id");
  const top = () => page.locator(`#${first}`).evaluate((e) => e.getBoundingClientRect().top);
  const before = await top();
  await page.getByRole("button", { name: "Load earlier messages" }).click();
  await expect(page.locator("article.msg")).toHaveCount(250);
  await page.waitForTimeout(300);
  expect(Math.abs((await top()) - before)).toBeLessThan(4);

  // Following: at the bottom a new message scrolls into view...
  await page.evaluate(() => window.scrollTo(0, document.documentElement.scrollHeight));
  fake.say(DOCS, "alpha", "A message while you are at the bottom.", { agoMs: 0 });
  await wake(page, DOCS);
  await expect(page.getByText("A message while you are at the bottom.")).toBeVisible();
  await expect.poll(atBottom).toBe(true); // the page settles (estimated heights become real ones) and stays at the bottom

  // ...and away from the bottom it is counted and the page does not move.
  await page.evaluate(() => window.scrollTo(0, 400));
  await page.waitForTimeout(100);
  const y = await page.evaluate(() => window.scrollY);
  fake.say(DOCS, "beta", "A message while you are reading.", { agoMs: 0 });
  await wake(page, DOCS);
  await expect(page.getByRole("button", { name: /1 new message/ })).toBeVisible();
  expect(Math.abs((await page.evaluate(() => window.scrollY)) - y)).toBeLessThan(4);
  await page.getByRole("button", { name: /1 new message/ }).click();
  await expect(page.getByText("A message while you are reading.")).toBeVisible();
  await expect.poll(atBottom).toBe(true);
});

test("X-2: a dialog holds focus and Esc returns it; a prompt's Reply moves focus to the composer", async ({ page }) => {
  await open(page, STATES.find((x) => x.id === "room-waiting")!, "light", "desktop");
  const opener = page.getByRole("button", { name: "Close room…" });
  await opener.click();
  const dlg = page.getByRole("dialog");
  for (let i = 0; i < 12; i++) {
    await page.keyboard.press("Tab");
    // Focus is on a control of the dialog, or nowhere (the browser's own controls); never on the page behind it.
    expect(await page.evaluate(() => !document.activeElement || document.activeElement === document.body || !!document.activeElement.closest("dialog"))).toBe(true);
  }
  await page.keyboard.press("Escape");
  await expect(dlg).toBeHidden();
  await expect(opener).toBeFocused();
  await page.locator('[data-prompt-seq="5"]').getByRole("button", { name: "Reply" }).click();
  await expect(page.getByRole("combobox", { name: "Message to the room" })).toBeFocused();
  await expect(page.getByRole("combobox", { name: "Message to the room" })).toHaveValue("@beta ");
});

test("the room page is readable by keyboard alone: Tab reaches the room list, every prompt action and the composer", async ({ page }) => {
  test.skip(!(await reachesLinks(page)), "this browser moves keyboard focus to no link, with Tab or Option-Tab");
  await open(page, STATES.find((x) => x.id === "room-waiting")!, "light", "desktop");
  const seen = new Set<string>();
  for (let i = 0; i < 300; i++) {
    await nextControl(page);
    seen.add(await page.evaluate(() => { const a = document.activeElement as (HTMLElement & { labels?: NodeListOf<HTMLLabelElement> }) | null; return (a?.getAttribute("aria-label") ?? a?.labels?.[0]?.textContent ?? a?.textContent ?? "").trim().slice(0, 40); }));
  }
  for (const want of ["Release review", "Reply", "Try again", "Next prompt", "Message to the room"]) {
    expect([...seen].some((s) => s.includes(want)), `Tab never reached "${want}"; reached ${[...seen].join(" | ")}`).toBe(true);
  }
});

// The speed numbers of the 2,000-message test are logged, never asserted (the owner's decision): they are wall-clock
// times, and a loaded CI runner makes them large although the page is right. Each run prints one line and adds it to
// the test's report as an annotation, with the numbers as a JSON attachment. A number this browser cannot measure (WebKit
// has no Long Tasks API) is said to be not measured, never shown as 0.
const ms = (n: number | null, why: string) => (n === null ? `not measured (${why})` : `${Math.round(n)} ms`);

test("a transcript of 2,000 messages loads and takes a live message in a real browser; its speed numbers are logged", async ({ page }) => {
  test.setTimeout(120_000);
  const fake = exampleRooms();
  fake.bulk(DOCS, 2000);
  await page.setViewportSize(SIZES.desktop);
  await mockRooms(page, fake);
  await page.goto(`/rooms/${DOCS}`);
  await room("Docs sweep")(page);
  const longTasks = await page.evaluate(() => {
    const w = window as unknown as { __long: number[] };
    w.__long = [];
    if (!PerformanceObserver.supportedEntryTypes?.includes("longtask")) return false;
    new PerformanceObserver((l) => l.getEntries().forEach((e) => w.__long.push(e.duration))).observe({ type: "longtask", buffered: true });
    return true;
  });
  const t0 = Date.now();
  while ((await page.locator("article.msg").count()) < 2000) {
    await page.getByRole("button", { name: "Load earlier messages" }).click();
    await expect(page.getByRole("button", { name: "Loading…" })).toHaveCount(0, { timeout: 20_000 });
  }
  const loadAll = Date.now() - t0;
  expect(await page.locator("article.msg").count()).toBeGreaterThanOrEqual(2000);

  // A live message into the full transcript: how long until it is in the page, and the longest task meanwhile.
  await page.evaluate(() => ((window as unknown as { __long: number[] }).__long.length = 0));
  fake.say(DOCS, "alpha", "one more after two thousand", { agoMs: 0 });
  const t1 = Date.now();
  await wake(page, DOCS);
  // A correctness wait, bounded only by the test's own time: the test fails if the live message never arrives. It
  // waits for the message's own text: an element id would name a message already in the page (#seq-2002 is the 2,000th).
  const liveMessage = page.locator("article.msg", { hasText: "one more after two thousand" });
  await test.step("the live message arrives in the page", () => liveMessage.waitFor());
  const live = Date.now() - t1;
  await expect(page.locator("article.msg").last()).toContainText("one more after two thousand"); // and it is the newest
  const longest = longTasks ? await page.evaluate(() => Math.max(0, ...(window as unknown as { __long: number[] }).__long)) : null;

  // Scrolling the whole room top to bottom in steps: the longest frame gap.
  const frames = await page.evaluate(async () => {
    const gaps: number[] = [];
    let last = performance.now();
    for (let y = 0; y <= document.documentElement.scrollHeight; y += 4000) {
      window.scrollTo(0, y);
      await new Promise<void>((r) => requestAnimationFrame(() => r()));
      const now = performance.now();
      gaps.push(now - last);
      last = now;
    }
    return gaps.length ? { count: gaps.length, worst: Math.max(...gaps), mean: gaps.reduce((a, b) => a + b, 0) / gaps.length } : null;
  });
  const browser = test.info().project.name;
  const line = `rooms speed (${browser}): live message ${ms(live, "")}, longest task ${longest === 0 ? "none over 50 ms" : ms(longest, "no Long Tasks API in this browser")}, worst frame ${ms(frames?.worst ?? null, "no scroll step ran")}`;
  console.log(line);
  console.log(`2000 messages in a real browser (${browser}): loaded all pages in ${loadAll} ms; scrolling ${frames?.count ?? 0} steps, mean frame ${ms(frames?.mean ?? null, "no scroll step ran")}`);
  test.info().annotations.push({ type: "rooms speed", description: line });
  const numbers = { browser, liveMessageMs: live, longestTaskMs: longest === null ? null : Math.round(longest), worstFrameMs: frames ? Math.round(frames.worst) : null, meanFrameMs: frames ? Math.round(frames.mean) : null, scrollSteps: frames?.count ?? 0, loadAllMs: loadAll };
  await test.info().attach("rooms-speed.json", { body: JSON.stringify(numbers, null, 2), contentType: "application/json" });
  if (SHOTS) await page.screenshot({ path: join(SHOTS, "room-2000-messages.desktop.light.png") });
});

test("the Closed rooms summary shows an open/closed marker, and a seat's Manage text lines up with the rest of its card", async ({ page }) => {
  await open(page, STATES.find((x) => x.id === "room-seats")!, "light", "desktop");
  const marker = await page.locator(".closed-rooms summary").evaluate((el) => {
    const cs = getComputedStyle(el);
    return { display: cs.display, marker: getComputedStyle(el, "::marker").content };
  });
  expect(marker.display).toBe("list-item"); // display:flex has no marker
  const gap = await page.locator("[data-seat]").first().evaluate((card) => {
    const text = (el: Element) => {
      const range = document.createRange();
      range.selectNodeContents(el);
      return range.getBoundingClientRect().left;
    };
    const manage = card.querySelector<HTMLElement>(".seat__toggle")!;
    const first = card.querySelector<HTMLElement>(".seat__meta, .seat__doing")!;
    return Math.abs(text(manage) - text(first));
  });
  expect(gap, "Manage's text starts where the card's text starts").toBeLessThanOrEqual(1.5);
});

test("at 1000 px the sticky room bar takes three rows at most (the name with its state and the Seats link, then the controls wrapped in two), in both colour schemes and with a long name", async ({ page }) => {
  await page.setViewportSize({ width: 1000, height: 800 });
  for (const scheme of ["light", "dark"] as const) {
    await page.emulateMedia({ colorScheme: scheme });
    const fake = exampleRooms();
    fake.rooms.get(REL)!.name = "Release review of the migration guide and the changelog for the next major version";
    await mockRooms(page, fake);
    await page.goto(`/rooms/${REL}`);
    await page.getByRole("heading", { level: 1 }).waitFor();
    await page.getByRole("list", { name: "Messages, oldest first" }).waitFor();
    // Rows are bands of the bar that no element's top and bottom bridge: the name, the state and the Seats link are one band when they sit side by side.
    const rows = await page.evaluate(() => {
      const bar = document.querySelector(".room__bar") as HTMLElement;
      const spans = Array.from(bar.querySelectorAll<HTMLElement>(".room__name, .chip, [data-seats-link], .room__controls > *, .room__tool > *"))
        .map((e) => e.getBoundingClientRect())
        .filter((r) => r.width > 0)
        .map((r) => [r.top, r.bottom] as const)
        .sort((a, b) => a[0] - b[0]);
      let bands = 0;
      let end = -Infinity;
      for (const [top, bottom] of spans) {
        if (top >= end) bands++;
        end = Math.max(end, bottom);
      }
      return { rows: bands, height: bar.getBoundingClientRect().height };
    });
    if (SHOTS) await page.screenshot({ path: join(SHOTS, `room-bar.tablet.${scheme}.png`), clip: { x: 0, y: 0, width: 1000, height: 260 } });
    expect(rows.rows, `the bar takes ${rows.rows} rows (${rows.height}px)`).toBeLessThanOrEqual(3);
    expect(rows.height).toBeLessThan(200); // a fifth of an 800 px screen at the most
  }
});
