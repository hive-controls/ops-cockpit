// Contract 1.8 screens in a browser against the REAL ops-cockpit server (no /v1 request is mocked): a timed discussion
// started, extended and ended by the signed-in person; a seat's shown name set, refused and cleared; and the owner's
// @all with the server's summary line. Chromium runs it at a desktop width and checks the phone width at each step;
// WebKit runs it as an iPhone. Each step is checked with axe and for sideways scroll, and with COCKPIT_SCREENSHOT_DIR
// set it writes screenshots. Seats are machine-token callers over plain HTTP, as the kit's daemon and agents are.
import AxeBuilder from "@axe-core/playwright";
import { randomBytes } from "node:crypto";
import { mkdirSync } from "node:fs";
import { join } from "node:path";
import { expect, test, type Page } from "@playwright/test";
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

const bar = (page: Page) => page.getByRole("region", { name: "Discussion" });
/**
 * Presses a button of the discussion bar. At an iPhone's size the sticky header and the composer's dock leave the bar a
 * narrow band that no automatic scroll lands a pointer in (a person scrolls it there); the keyboard reaches it anywhere,
 * so WebKit presses Enter on it and Chromium clicks.
 */
const press = async (page: Page, name: string) => {
  const b = bar(page).getByRole("button", { name, exact: true });
  if (isWebKit(page)) await b.press("Enter");
  else await b.click();
};
const state = (page: Page) => page.getByTestId("discussion-state");
const box = (page: Page) => page.getByRole("combobox", { name: "Message to the room" });
const effect = (page: Page) => page.getByTestId("composer-effect");
const sysnote = (page: Page, text: string) => page.locator(".sysnote", { hasText: text });

test("a discussion: the person starts it here, sees the banner, writes, extends it and ends it", async ({ page }) => {
  test.setTimeout(180_000);
  const csp = await watchCsp(page);
  const room = await makeRoom("Design talk", ["scout", "ranger"]);
  await open(page, `/rooms/${room}`);
  await expect(page.getByRole("button", { name: "Start a discussion…" })).toBeVisible();
  await check(page, "discussion-start-offered");

  // Start: the dialog, a length, one click. The server took it from this browser's session (a cookie, no bearer).
  await press(page, "Start a discussion…");
  const dlg = page.getByRole("dialog", { name: "Start a discussion?" });
  await expect(dlg).toContainText("It is limited so that seats never talk for long without you");
  await dlg.getByRole("combobox", { name: "How long, from now" }).selectOption("30");
  await check(page, "discussion-start-dialog");
  await dlg.getByRole("button", { name: "Start discussion" }).click();
  await expect(dlg).toBeHidden();
  await expect(state(page)).toContainText("Discussion on until");
  await expect(state(page)).toContainText("unless you write here. 0 of 60 turns used.");
  await expect(sysnote(page, "Discussion on until")).toBeVisible();
  await expect(page.locator(`a[data-room-id="${room}"]`).getByTestId("room-discussion")).toBeAttached();
  const started = (await detail(room)).room.discussion;
  expect(started.ended_reason ?? "").toBe("");
  await check(page, "discussion-on");

  // A message from the person: the preview says every seat gets a turn; sending moves the away time (a person's word).
  await page.waitForTimeout(1100); // the away time is to the second: a later word moves it later
  await box(page).fill("What would you change first?");
  await expect(effect(page)).toContainText("Discussion on: 2 seats get a turn and reply only if they add something new.");
  await page.getByRole("button", { name: "Send", exact: true }).click();
  await expect(page.locator("article.msg", { hasText: "What would you change first?" })).toBeVisible();
  await expect.poll(async () => Date.parse((await detail(room)).room.discussion.away_at)).toBeGreaterThan(Date.parse(started.away_at));
  const turns = (await detail(room)).turns ?? [];
  expect(turns.filter((t: { status: string }) => t.status === "queued").map((t: { seat: string }) => t.seat).sort()).toEqual(["ranger", "scout"]);
  await seatPosts(room, "scout", "I would start with the error messages.");
  await expect(page.locator("article.msg", { hasText: "start with the error messages" })).toBeVisible({ timeout: 15_000 });
  await expect(state(page)).toContainText(/[12] of 60 turns used\./, { timeout: 15_000 });

  // Change the end: a dialog, one click; the turns used stay.
  await press(page, "Change end…");
  const change = page.getByRole("dialog", { name: "Change when the discussion ends?" });
  await change.getByRole("combobox", { name: "How long, from now" }).selectOption("60");
  await change.getByRole("button", { name: "Set the end" }).click();
  await expect(change).toBeHidden();
  await expect(sysnote(page, "Discussion extended: it now ends at")).toBeVisible();
  const extended = (await detail(room)).room.discussion;
  expect(Date.parse(extended.until) - Date.parse(started.until)).toBeGreaterThan(25 * 60_000);
  expect(extended.turns_used).toBeGreaterThan(0);

  // End it now: two steps, then the reason in the owner's words; a start is offered again.
  await press(page, "End discussion");
  await press(page, "Confirm end");
  await expect(state(page)).toHaveText(/Discussion ended: you turned it off\./);
  await expect(sysnote(page, "Discussion ended: the owner turned it off.")).toBeVisible();
  await expect(bar(page).getByRole("button", { name: "Start a discussion…" })).toBeVisible();
  expect((await detail(room)).room.discussion.ended_reason).toBe("off");
  await check(page, "discussion-ended");
  expect(await csp.violations()).toEqual([]);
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
