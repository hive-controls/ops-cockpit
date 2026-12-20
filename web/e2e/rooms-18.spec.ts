// Contract 1.8 screens in a browser against the REAL ops-cockpit server (no /v1 request is mocked): a timed discussion
// started, extended and ended by the signed-in person; a seat's shown name set, refused and cleared; and the owner's
// @all with the server's summary line. Chromium runs it at a desktop width and checks the phone width at each step;
// WebKit runs it as an iPhone. Each step is checked with axe and for sideways scroll, and with COCKPIT_SCREENSHOT_DIR
// set it writes screenshots. Seats are machine-token callers over plain HTTP, as the kit's daemon and agents are.
import AxeBuilder from "@axe-core/playwright";
import { randomBytes } from "node:crypto";
import { mkdirSync } from "node:fs";
import { join } from "node:path";
import { expect, test, type Locator, type Page } from "@playwright/test";
import { SCENARIO_MACHINE } from "../tests/roomsScenario";
import { origin, serverAt, watchCsp } from "./harness";
import { call, ok, startReal, type Real } from "./realServer";

const PORT = 9; // not one of the config's servers: this file owns port 9 (harness.ts origin)
test.use(serverAt(PORT));
test.describe.configure({ mode: "serial" }); // one server; a shown name belongs to the seat, across rooms

const SHOTS = process.env.COCKPIT_SCREENSHOT_DIR;
if (SHOTS) mkdirSync(SHOTS, { recursive: true });
const DESKTOP = { width: 1440, height: 900 };
const PHONE = { width: 360, height: 740 };

let real: Real;
test.beforeAll(async () => {
  test.setTimeout(240_000);
  real = await startReal(origin(PORT));
  for (const [handle, wake] of [["scout", "poll"], ["ranger", "t3"], ["drifter", "poll"]] as const) {
    await ok(call(real.machine, "POST", "/v1/rooms/seats/take", { handle, repo: `repo-${handle}`, machine_id: SCENARIO_MACHINE, runtime: "claude", session_id: `session-${handle}`, wake_kind: wake, ...(wake === "t3" ? { wake_address: `thread-${handle}` } : {}) }), `take ${handle}`);
  }
});
test.afterAll(async () => {
  await real?.stop();
});

const human = (action: string, body: unknown) => ok(call(real.human, "POST", `/v1/rooms/owner/${action}`, body), action);
const detail = (room: string) => ok(call(real.human, "GET", `/v1/rooms/${room}`), "detail");
const seatPosts = (room: string, seat: string, text: string) => ok(call(real.machine, "POST", "/v1/rooms/post", { room, seat, id: `${seat}-${randomBytes(4).toString("hex")}`, text }), `post as ${seat}`);
const makeRoom = async (name: string, members: string[]) => String((await human("create", { name, members })).room);
const isWebKit = (page: Page) => page.context().browser()?.browserType().name() === "webkit";

async function open(page: Page, path: string) {
  await page.context().addCookies(real.cookies);
  if (!isWebKit(page)) await page.setViewportSize(DESKTOP);
  await page.goto(path);
  // At a phone's width the seats are a tab of their own, under the heading "Seats (n)" and no room heading.
  const ready = path.includes("seats=1") ? page.getByRole("heading", { name: /^Seats \(/ }) : page.getByRole("heading", { level: 1 }).first();
  await expect(ready).toBeVisible();
}

/** axe (no serious or critical finding) and no sideways scroll, at this browser's width and, in Chromium, at a phone's too; a screenshot of each. */
async function check(page: Page, name: string, path?: string, top = true) {
  const policy = await page.evaluate(() => (window as unknown as { __csp?: string[] }).__csp);
  const sizes = isWebKit(page) ? [["phone-webkit", undefined] as const] : ([["desktop", DESKTOP], ["phone", PHONE]] as const);
  for (const [size, viewport] of sizes) {
    if (viewport) await page.setViewportSize(viewport);
    if (path && size === "phone") await page.goto(path); // the phone's seats are a tab of their own: the path names it
    await page.waitForTimeout(250);
    // The room opens at its newest message; the new controls are at its top, in whichever box scrolls.
    if (top) await page.evaluate(() => [document.scrollingElement, ...document.querySelectorAll("*")].forEach((e) => e && e.scrollTop > 0 && (e.scrollTop = 0)));
    const results = await new AxeBuilder({ page }).withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "best-practice"]).analyze();
    const bad = results.violations.filter((v) => v.impact === "serious" || v.impact === "critical");
    expect(bad.map((v) => `${v.id}: ${v.nodes.map((n) => n.target.join(" ")).join(" | ")}`), `${name} at ${size}`).toEqual([]);
    const over = await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth);
    expect(over, `${name} overflows sideways by ${over}px at ${size}`).toBeLessThanOrEqual(0);
    if (SHOTS) {
      // A screenshot injects a style element of Playwright's own, which the page's CSP refuses and WebKit reports: the
      // page's own record is checked first, as rooms.spec.ts does, and the screenshot's refusals are then dropped.
      if (policy) expect(await page.evaluate(() => (window as unknown as { __csp: string[] }).__csp), `${name}: the page's CSP record`).toEqual([]);
      await page.screenshot({ path: join(SHOTS, `rooms18-${name}.${size}.png`) });
      if (policy) await page.evaluate(() => ((window as unknown as { __csp: string[] }).__csp.length = 0));
    }
  }
  if (!isWebKit(page)) await page.setViewportSize(DESKTOP);
  if (path) await page.goto(path); // the same page in both browsers afterwards: controls closed, as a fresh load has them
}

/** A real pointer press: a tap on the iPhone (WebKit, a touch screen), a click in Chromium. Each fails if anything covers the control. */
const tap = (page: Page, target: Locator) => (isWebKit(page) ? target.tap() : target.click());
const startButton = (page: Page) => page.locator(".room__controls").getByRole("button", { name: "Start a discussion…" });
const state = (page: Page) => page.getByTestId("discussion-state");
const box = (page: Page) => page.getByRole("combobox", { name: "Message to the room" });
const effect = (page: Page) => page.getByTestId("composer-effect");
const sysnote = (page: Page, text: string) => page.locator(".sysnote", { hasText: text });

test("a discussion: the person starts it here, sees it next to Send, writes, extends it and ends it, all by taps on a phone", async ({ page }) => {
  test.setTimeout(180_000);
  const csp = await watchCsp(page);
  const room = await makeRoom("Design talk", ["scout", "ranger"]);
  await open(page, `/rooms/${room}`);
  await expect(startButton(page)).toBeVisible();
  await expect(state(page)).toHaveCount(0); // never had one: nothing next to Send
  await check(page, "discussion-start-offered");

  // Start: the dialog, a length, one tap. The server took it from this browser's session (a cookie, no bearer).
  await tap(page, startButton(page));
  const dlg = page.getByRole("dialog", { name: "Start a discussion?" });
  await expect(dlg).toContainText("It is limited so that seats never talk for long without you");
  await dlg.getByRole("combobox", { name: "How long, from now" }).selectOption("30");
  await check(page, "discussion-start-dialog");
  await tap(page, dlg.getByRole("button", { name: "Start discussion" }));
  await expect(dlg).toBeHidden();
  await expect(state(page)).toContainText("Discussion until");
  await expect(state(page)).toContainText("0/60 turns");
  await expect(startButton(page)).toHaveCount(0);
  await expect(sysnote(page, "Discussion on until")).toBeVisible();
  await expect(page.locator(`a[data-room-id="${room}"]`).getByTestId("room-discussion")).toBeAttached();
  const started = (await detail(room)).room.discussion;
  expect(started.ended_reason ?? "").toBe("");
  await check(page, "discussion-on", undefined, false);

  // The one control opens the rest: when it ends, the away time, the turns, and the controls.
  await tap(page, state(page));
  let details = page.getByRole("dialog", { name: "Discussion on" });
  await expect(details.getByTestId("discussion-detail")).toContainText("unless you write here. 0 of 60 turns used.");
  await check(page, "discussion-on-dialog", undefined, false);
  await tap(page, details.getByRole("button", { name: "Close", exact: true }));
  await expect(details).toBeHidden();

  // A message from the person: the preview says how many seats get a turn; sending moves the away time (a person's word).
  await page.waitForTimeout(1100); // the away time is to the second: a later word moves it later
  await box(page).fill("What would you change first?");
  await expect(effect(page)).toContainText("Discussion on: 2 seats get a turn.");
  await tap(page, page.getByRole("button", { name: "Send", exact: true }));
  await expect(page.locator("article.msg", { hasText: "What would you change first?" })).toBeVisible();
  await expect.poll(async () => Date.parse((await detail(room)).room.discussion.away_at)).toBeGreaterThan(Date.parse(started.away_at));
  const turns = (await detail(room)).turns ?? [];
  expect(turns.filter((t: { status: string }) => t.status === "queued").map((t: { seat: string }) => t.seat).sort()).toEqual(["ranger", "scout"]);
  await seatPosts(room, "scout", "I would start with the error messages.");
  await expect(page.locator("article.msg", { hasText: "start with the error messages" })).toBeVisible({ timeout: 15_000 });
  await expect(state(page)).toContainText(/[12]\/60 turns/, { timeout: 15_000 });

  // Change the end: from the control's dialog, one more dialog, one tap; the turns used stay.
  await tap(page, state(page));
  await tap(page, page.getByRole("dialog", { name: "Discussion on" }).getByRole("button", { name: "Change end…" }));
  const change = page.getByRole("dialog", { name: "Change when the discussion ends?" });
  await change.getByRole("combobox", { name: "How long, from now" }).selectOption("60");
  await tap(page, change.getByRole("button", { name: "Set the end" }));
  await expect(change).toBeHidden();
  await expect(sysnote(page, "Discussion extended: it now ends at")).toBeVisible();
  const extended = (await detail(room)).room.discussion;
  expect(Date.parse(extended.until) - Date.parse(started.until)).toBeGreaterThan(25 * 60_000);
  expect(extended.turns_used).toBeGreaterThan(0);

  // End it now: two taps in the control's dialog; the dialog then says why it ended and offers a new start.
  await tap(page, state(page));
  details = page.getByRole("dialog", { name: "Discussion on" });
  await tap(page, details.getByRole("button", { name: "End discussion" }));
  await tap(page, details.getByRole("button", { name: "Confirm end" }));
  const ended = page.getByRole("dialog", { name: "Discussion ended" });
  await expect(ended.getByTestId("discussion-detail")).toHaveText("Discussion ended: you turned it off.");
  await expect(ended.getByRole("button", { name: "Start a discussion…" })).toBeVisible();
  await expect(state(page)).toContainText("ended: turned off");
  await check(page, "discussion-ended-dialog", undefined, false);
  await tap(page, ended.getByRole("button", { name: "Close", exact: true }));
  await expect(sysnote(page, "Discussion ended: the owner turned it off.")).toBeVisible();
  await expect(startButton(page)).toBeVisible();
  expect((await detail(room)).room.discussion.ended_reason).toBe("off");
  await check(page, "discussion-ended", undefined, false);
  expect(await csp.violations()).toEqual([]);
});

/**
 * The height the messages get on a phone: from the bottom of what sticks at the top (the shell's header, the room's name
 * line) to the top of what sticks at the bottom (the dock, the navigation), with the room at its newest message.
 */
async function messageRoom(page: Page) {
  return page.evaluate(() => {
    const r = (s: string) => document.querySelector(s)?.getBoundingClientRect();
    const top = Math.max(r(".shell__header")?.bottom ?? 0, r(".room__title")?.bottom ?? 0);
    const dock = r(".dock");
    const nav = r(".shell__nav");
    const bottom = Math.min(innerHeight, dock && dock.height > 0 ? dock.top : innerHeight, nav && nav.height > 0 ? nav.top : innerHeight);
    return Math.round(bottom - top);
  });
}
/**
 * main's numbers (282e719, no discussion feature), measured with messageRoom in the same room (two seats, the same eight
 * messages, the composer empty and not focused, scrolled to the newest message) by a throwaway copy of this test run
 * against main's own build: 350 px in Chromium at 360x740 and 404 px in WebKit (iPhone 15) at 390x844.
 */
const MAIN_MESSAGE_ROOM = { chromium: 350, webkit: 404 };

test("on a phone the discussion's control is in view at once, the preview stays at two lines, and the messages keep main's room", async ({ page }) => {
  test.setTimeout(180_000);
  const webkit = isWebKit(page);
  const room = await makeRoom("Long talk", ["scout", "ranger"]);
  for (let i = 0; i < 8; i++) await seatPosts(room, "scout", `Message ${i}: a line of text long enough to wrap once on a phone screen.`);
  await page.context().addCookies(real.cookies);
  const size = webkit ? { width: 390, height: 844 } : { width: 360, height: 740 };
  await page.setViewportSize(size);
  await page.goto(`/rooms/${room}`);
  await expect(page.locator("article.msg").first()).toBeVisible();
  await tap(page, startButton(page));
  await tap(page, page.getByRole("dialog", { name: "Start a discussion?" }).getByRole("button", { name: "Start discussion" }));
  await expect(state(page)).toContainText("0/60 turns");
  await page.evaluate(() => {
    (document.activeElement as HTMLElement | null)?.blur();
    window.scrollTo(0, document.documentElement.scrollHeight);
  });
  await page.waitForTimeout(300);
  await expect(state(page)).toBeInViewport({ ratio: 1 });
  // The phone drops the lead word (the line above says "Discussion on") and the away time, so the control shares Send's row.
  await expect(state(page).locator(".discussion-status__wide")).toBeHidden();
  const [sendBox, stateBox] = [await page.getByRole("button", { name: "Send", exact: true }).boundingBox(), await state(page).boundingBox()];
  expect(Math.abs(sendBox!.y + sendBox!.height / 2 - (stateBox!.y + stateBox!.height / 2)), "the control is on Send's row").toBeLessThan(8);
  await expect(effect(page)).toContainText("Discussion on: 2 seats get a turn.");
  const lines = await effect(page).evaluate((e) => {
    const cs = getComputedStyle(e);
    const lh = parseFloat(cs.lineHeight) || parseFloat(cs.fontSize) * 1.5;
    return Math.round(e.getBoundingClientRect().height / lh);
  });
  expect(lines, "the preview's lines").toBeLessThanOrEqual(2);
  const height = await messageRoom(page);
  const main = webkit ? MAIN_MESSAGE_ROOM.webkit : MAIN_MESSAGE_ROOM.chromium;
  test.info().annotations.push({ type: "message room", description: `${height} px at ${size.width}x${size.height} (main: ${main} px)` });
  console.log(`MESSAGE-ROOM ${webkit ? "webkit" : "chromium"} ${size.width}x${size.height}: ${height} px (main ${main} px)`);
  expect(height, "the messages' height on a phone, against main's").toBeGreaterThanOrEqual(main);
  if (SHOTS) await page.screenshot({ path: join(SHOTS, `rooms18-discussion-phone-height.${webkit ? "phone-webkit" : "phone"}.png`) });
  // The control opens where it is, with a tap.
  await tap(page, state(page));
  await expect(page.getByRole("dialog", { name: "Discussion on" })).toBeVisible();
});

test("a shown name: set from the roster, a refusal in the server's words, cleared again; @name in the composer names the handle", async ({ page }) => {
  test.setTimeout(180_000);
  const csp = await watchCsp(page);
  const room = await makeRoom("Naming", ["scout", "ranger"]);
  const seats = `/rooms/${room}?seats=1`;
  await open(page, seats);
  const row = page.locator('[data-seat="scout"]');
  await row.getByRole("button", { name: /Manage/ }).click();
  const name = row.getByRole("textbox", { name: "Shown name" });
  await name.fill("reader");
  await row.getByRole("button", { name: "Save name" }).click();
  await expect(row.locator(".seat__shown")).toHaveText("reader");
  await expect(row).toContainText("Shown as reader; mention it as @scout.");
  await check(page, "shown-name-roster", seats);

  // A name that passes for another seat's handle: the server's 409 and its hint, as they come.
  await row.getByRole("button", { name: /Manage/ }).click();
  await row.getByRole("textbox", { name: "Shown name" }).fill("ranger-2");
  await row.getByRole("button", { name: "Save name" }).click();
  await expect(row.getByRole("alert")).toContainText("the alias ranger-2 passes for @ranger");
  await expect(row.getByRole("alert")).toContainText("choose a name that does not start with ranger");
  await check(page, "shown-name-refused");

  // The room's transcript has the server's line; the composer says which handle wakes the seat.
  await page.goto(`/rooms/${room}`);
  await expect(sysnote(page, "@scout is now shown as reader (mention it as @scout)")).toBeVisible();
  await box(page).fill("@reader could you look? ");
  await expect(effect(page)).toContainText("Reader is the shown name of @scout: write @scout to wake it.");

  // Clear it.
  await page.goto(seats);
  await row.getByRole("button", { name: /Manage/ }).click();
  await row.getByRole("button", { name: "Clear name" }).click();
  await expect(row.locator(".seat__shown")).toHaveCount(0);
  expect((await detail(room)).members.find((m: { handle: string }) => m.handle === "scout").alias ?? "").toBe("");
  await page.goto(`/rooms/${room}`);
  await expect(sysnote(page, "@scout is no longer shown by another name")).toBeVisible();
  expect(await csp.violations()).toEqual([]);
});

test("@all: the preview counts the seats it wakes first and names the muted one; the server's line says the same", async ({ page }) => {
  test.setTimeout(180_000);
  const csp = await watchCsp(page);
  const room = await makeRoom("Everyone", ["scout", "ranger", "drifter"]);
  await human("mute", { room, seat: "drifter", on: true });
  await open(page, `/rooms/${room}`);
  await box(page).fill("@all please post your status");
  await expect(effect(page)).toContainText("@all wakes 2 seats. Not woken: @drifter (muted).");
  await check(page, "all-preview", undefined, false);
  await page.getByRole("button", { name: "Send", exact: true }).click();
  await expect(page.locator("article.msg", { hasText: "please post your status" })).toBeVisible();
  await expect(sysnote(page, "@all from the owner: waking 2 seats")).toBeVisible();
  const turns = (await detail(room)).turns ?? [];
  expect(turns.map((t: { seat: string }) => t.seat).sort()).toEqual(["ranger", "scout"]);
  expect(await csp.violations()).toEqual([]);
});
