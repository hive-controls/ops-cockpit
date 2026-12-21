// Every owner action of the chatrooms screen, driven in a browser against the REAL ops-cockpit server (no /v1 request is
// mocked): what the page shows once the server has answered, and the same after a reload, which is what the server holds.
// Seats are machine-token callers over plain HTTP (a poll seat posts; a t3 seat's daemon claims and reports done), as the
// kit's daemon does. Names are invented. The server and its helpers are in realServer.ts.
import { randomBytes } from "node:crypto";
import { mkdirSync } from "node:fs";
import { join } from "node:path";
import { expect, test, type Page } from "@playwright/test";
import { SCENARIO_MACHINE } from "../tests/roomsScenario";
import { origin, serverAt, watchCsp } from "./harness";
import { call, ok, startReal, type Real } from "./realServer";

const PORT = 7; // not one of the config's servers: this file owns port 7 (harness.ts origin)
test.use(serverAt(PORT));
test.describe.configure({ mode: "default" }); // each test has rooms of its own; they share one server

let real: Real;
test.beforeAll(async () => {
  test.setTimeout(240_000);
  real = await startReal(origin(PORT));
  for (const [handle, wake] of [["scout", "poll"], ["ranger", "t3"], ["drifter", "poll"], ["visitor", "poll"]] as const) {
    await ok(call(real.machine, "POST", "/v1/rooms/seats/take", { handle, repo: `repo-${handle}`, machine_id: SCENARIO_MACHINE, runtime: "claude", session_id: `session-${handle}`, wake_kind: wake, ...(wake === "t3" ? { wake_address: `thread-${handle}` } : {}) }), `take ${handle}`);
  }
});
test.afterAll(async () => {
  await real?.stop();
});

const human = (action: string, body: unknown) => ok(call(real.human, "POST", `/v1/rooms/owner/${action}`, body), action);
const seatPosts = (room: string, seat: string, text: string) => ok(call(real.machine, "POST", "/v1/rooms/post", { room, seat, id: `${seat}-${randomBytes(4).toString("hex")}`, text }), `post as ${seat}`);
const claim = () => ok(call(real.machine, "POST", "/v1/rooms/relay/claim", { label: "e2e", machine_id: SCENARIO_MACHINE, relay_started_at: "2026-12-17T00:00:00Z", repos: [], runtimes: [] }), "claim");
const done = (turn: number, okay: boolean, reason?: string) => ok(call(real.machine, "POST", "/v1/rooms/relay/done", { turn_id: turn, machine_id: SCENARIO_MACHINE, ok: okay, ...(reason ? { reason } : {}) }), "done");
const detail = (room: string) => ok(call(real.human, "GET", `/v1/rooms/${room}`), "detail");
const makeRoom = async (name: string, members: string[], extra: object = {}) => String((await human("create", { name, members, ...extra })).room);

async function open(page: Page, path: string) {
  await page.context().addCookies(real.cookies);
  await page.goto(path);
  await expect(page.getByRole("heading", { level: 1 }).first()).toBeVisible();
}

/** Asserts what the page shows, reloads it, and asserts the same: the server, not the page, held the change. */
async function nowAndAfterReload(page: Page, check: () => Promise<void>) {
  await check();
  await page.reload();
  await expect(page.getByRole("heading", { level: 1 }).first()).toBeVisible();
  await check();
}

const seatRow = (page: Page, h: string) => page.locator(`[data-seat="${h}"]`);
const manage = (page: Page, h: string) => seatRow(page, h).getByRole("button", { name: /Manage/ }).click();
const turnlines = (page: Page) => page.locator(".turnline");
const listLink = (page: Page, id: string) => page.locator(`a[data-room-id="${id}"]`);

const SHOTS = process.env.COCKPIT_SCREENSHOT_DIR;
if (SHOTS) mkdirSync(SHOTS, { recursive: true });
const shot = async (page: Page, name: string) => {
  if (SHOTS) await page.screenshot({ path: join(SHOTS, `room-real-${name}.desktop.light.png`) });
};

test("remove_member: the seat leaves, its queued turn is cancelled with the server's reason", async ({ page }) => {
  const csp = await watchCsp(page);
  const room = await makeRoom("Remove Probe", ["scout", "drifter"]);
  await human("send", { room, text: "@scout please look", id: "m1" });
  await open(page, `/rooms/${room}`);
  await expect(seatRow(page, "scout")).toContainText("Waking");
  await manage(page, "scout");
  await seatRow(page, "scout").getByRole("button", { name: "Remove from this room" }).click();
  await seatRow(page, "scout").getByRole("button", { name: "Confirm remove" }).click();
  await nowAndAfterReload(page, async () => {
    await expect(seatRow(page, "scout")).toHaveCount(0);
    await expect(seatRow(page, "drifter")).toBeVisible();
    await expect(page.locator("[data-seats-link]")).toContainText("Seats (1)");
    await expect(turnlines(page).filter({ hasText: "the owner removed the seat from the room" })).toHaveAttribute("data-turn-status", "cancelled");
  });
  expect((await detail(room)).members.map((m: { handle: string }) => m.handle)).toEqual(["drifter"]);
  expect(await csp.violations()).toEqual([]);
});

test("a t3 seat: the daemon claims, a failed turn waits on the owner, Try again starts another, and the daemon's pass ends it", async ({ page }) => {
  const room = await makeRoom("T3 Flow", ["ranger", "scout"]);
  await human("send", { room, text: "@ranger please run the tests", id: "t1" });
  await open(page, `/rooms/${room}`);
  // Queued, and no daemon of this machine has claimed yet: the server says so.
  await expect(seatRow(page, "ranger")).toContainText("Waking");
  await expect(seatRow(page, "ranger")).toContainText("Daemon not answering");
  await expect(turnlines(page).first()).toHaveAttribute("data-turn-status", "queued");
  await expect(listLink(page, room)).toContainText("Working");

  // The daemon claims: the page learns it by the server's wake.
  const claimed = await claim();
  await expect(turnlines(page).first()).toHaveAttribute("data-turn-status", "running", { timeout: 15_000 });
  await expect(seatRow(page, "ranger")).toContainText("Working");
  await nowAndAfterReload(page, async () => {
    await expect(turnlines(page).first()).toHaveAttribute("data-turn-status", "running");
  });

  // It reports a failure: the turn says why, the room waits on the owner in the server's words, Try again is offered.
  await done(claimed.turns[0].turn_id, false, "the session did not answer");
  await nowAndAfterReload(page, async () => {
    await expect(turnlines(page).first()).toHaveAttribute("data-turn-status", "failed");
    await expect(turnlines(page).first()).toContainText("@ranger could not be reached: the session did not answer");
    await expect(page.locator(".room__reason")).toContainText("@ranger's turn failed: the session did not answer");
    await expect(listLink(page, room)).toContainText("Waiting on you");
    await expect(page.getByRole("button", { name: "Try again" })).toBeVisible();
  });
  await shot(page, "failed-turn");

  // Try again (force_turn): a new turn is queued, and the failed one no longer waits.
  await page.getByRole("button", { name: "Try again" }).click();
  await nowAndAfterReload(page, async () => {
    await expect(turnlines(page)).toHaveCount(2);
    await expect(turnlines(page).last()).toHaveAttribute("data-turn-status", "queued");
    await expect(page.getByRole("button", { name: "Try again" })).toHaveCount(0);
    await expect(page.locator(".room__reason")).toHaveCount(0);
  });
  const second = await claim();
  await done(second.turns[0].turn_id, true);
  await nowAndAfterReload(page, async () => {
    await expect(turnlines(page).last()).toHaveAttribute("data-turn-status", "silent");
    await expect(turnlines(page).last()).toContainText("read it and posted nothing");
    await expect(seatRow(page, "ranger")).toContainText("Idle");
    await expect(listLink(page, room)).toContainText("Quiet");
  });
});

test("force_turn from the roster: a poll seat is asked to take a turn and the turn shows", async ({ page }) => {
  const room = await makeRoom("Forced Turn", ["scout"]);
  await open(page, `/rooms/${room}`);
  await manage(page, "scout");
  await seatRow(page, "scout").getByRole("button", { name: "Take a turn" }).click();
  await nowAndAfterReload(page, async () => {
    await expect(turnlines(page)).toHaveCount(1);
    await expect(turnlines(page).first()).toHaveAttribute("data-turn-status", "queued");
    await expect(seatRow(page, "scout")).toContainText("Waking");
  });
  const body = await detail(room);
  expect(body.turns[0].trigger).toBe("owner");
});

test("pause and resume, mute and unmute, set_budget: each is what the server holds after a reload", async ({ page }) => {
  const room = await makeRoom("Controls", ["scout", "drifter"]);
  await open(page, `/rooms/${room}`);

  await page.getByRole("button", { name: "Pause room" }).click();
  await nowAndAfterReload(page, async () => {
    await expect(page.getByRole("button", { name: "Resume room" })).toBeVisible();
    await expect(page.getByText("Paused — no turns will start.")).toBeVisible();
    await expect(listLink(page, room)).toContainText("Paused");
  });
  // A paused room records a message and starts no turn.
  await human("send", { room, text: "@scout still there?", id: "p1" });
  await expect(page.locator("article.msg", { hasText: "still there?" })).toBeVisible({ timeout: 15_000 });
  expect(await turnlines(page).count()).toBe(0);
  await page.getByRole("button", { name: "Resume room" }).click();
  await nowAndAfterReload(page, async () => {
    await expect(page.getByRole("button", { name: "Pause room" })).toBeVisible();
    await expect(page.getByText("Paused — no turns will start.")).toHaveCount(0);
  });

  await page.getByRole("button", { name: /Seat turns 6 of 6 left/ }).click();
  await page.getByRole("spinbutton", { name: "Seat turns" }).fill("3");
  await page.getByRole("button", { name: "Apply" }).click();
  await nowAndAfterReload(page, async () => {
    await expect(page.getByRole("button", { name: /Seat turns 3 of 3 left/ })).toBeVisible();
  });

  await manage(page, "scout");
  await seatRow(page, "scout").getByRole("button", { name: "Mute", exact: true }).click();
  await nowAndAfterReload(page, async () => {
    await expect(seatRow(page, "scout")).toContainText("Muted");
  });
  await manage(page, "scout");
  await expect(seatRow(page, "scout").getByRole("button", { name: "Unmute" })).toBeVisible();
  await human("send", { room, text: "@scout are you muted?", id: "p2" });
  await expect(page.locator("article.msg", { hasText: "are you muted?" })).toBeVisible({ timeout: 15_000 });
  await expect(page.getByText("@scout was not woken: is muted")).toBeVisible();
  await seatRow(page, "scout").getByRole("button", { name: "Unmute" }).click();
  await nowAndAfterReload(page, async () => {
    await expect(seatRow(page, "scout")).toContainText("Idle");
  });
});

test("close: a running t3 turn ends as a pass, and a closed room offers only a dismissal and Delete seat", async ({ page }) => {
  const room = await makeRoom("Close Probe", ["ranger", "scout"]);
  await human("send", { room, text: "@ranger last one", id: "c1" });
  await claim();
  await open(page, `/rooms/${room}`);
  await expect(turnlines(page).first()).toHaveAttribute("data-turn-status", "running");
  await page.getByRole("button", { name: "Close room…" }).click();
  await page.getByRole("dialog").getByRole("button", { name: "Close room" }).click();
  await nowAndAfterReload(page, async () => {
    await expect(page.getByText(/This room is closed\./)).toBeVisible();
    await expect(turnlines(page).first()).toHaveAttribute("data-turn-status", "silent");
    await expect(turnlines(page).first()).toContainText("the room was closed");
    await expect(page.getByRole("combobox", { name: "Message to the room" })).toHaveCount(0);
    for (const name of [/Pause room/, /Close room/, /Seat turns/, /Add seat/]) await expect(page.getByRole("button", { name })).toHaveCount(0);
    await expect(seatRow(page, "ranger")).toContainText("Idle");
  });
  await manage(page, "scout");
  await expect(seatRow(page, "scout").getByRole("button", { name: "Delete seat…" })).toBeEnabled();
  for (const name of ["Take a turn", "Mute", "Remove from this room"]) await expect(seatRow(page, "scout").getByRole("button", { name })).toHaveCount(0);
  // The server agrees that what is no longer offered would be refused.
  for (const [action, body] of [["send", { room, text: "x", id: "c2" }], ["pause", { room, on: true }], ["mute", { room, seat: "scout", on: true }]] as const) {
    expect((await call(real.human, "POST", `/v1/rooms/owner/${action}`, body)).status).toBe(409);
  }
  await page.goto("/rooms");
  await page.getByText("Closed rooms").click();
  await expect(listLink(page, room)).toContainText("Closed");
  await shot(page, "closed");
});

test("dismiss: an ask and a failed turn stop waiting on the owner", async ({ page }) => {
  const room = await makeRoom("Dismiss Probe", ["scout", "ranger"]);
  await seatPosts(room, "scout", "@owner may I proceed?");
  await human("send", { room, text: "@ranger go", id: "d1" });
  const claimed = await claim();
  await done(claimed.turns[0].turn_id, false, "the daemon lost the session");
  await open(page, `/rooms/${room}`);
  await expect(page.getByTestId("prompts-words")).toContainText("2 prompts waiting for your review");
  await expect(listLink(page, room)).toContainText("@scout asked you (#1) and 1 more");

  await page.getByRole("group", { name: "Request to you from @scout" }).getByRole("button", { name: "Dismiss", exact: true }).click();
  await nowAndAfterReload(page, async () => {
    await expect(page.getByRole("group", { name: "Request to you from @scout" })).toHaveCount(0);
    await expect(page.getByTestId("prompts-words")).toContainText("1 prompt waiting for your review");
    await expect(listLink(page, room)).toContainText("@ranger's turn failed: the daemon lost the session");
  });
  await page.locator(".turnline", { hasText: "could not be reached" }).getByRole("button", { name: "Dismiss", exact: true }).click();
  await nowAndAfterReload(page, async () => {
    await expect(page.getByTestId("prompts-words")).toContainText("Nothing waits on you");
    await expect(page.getByRole("button", { name: "Try again" })).toHaveCount(0);
    await expect(listLink(page, room)).toContainText("Quiet");
    await expect(seatRow(page, "ranger")).toContainText("Idle");
  });
});

test("delete_seat: the seat is gone from every room", async ({ page }) => {
  const a = await makeRoom("Delete Probe A", ["drifter", "scout"]);
  const b = await makeRoom("Delete Probe B", ["drifter"]);
  await open(page, `/rooms/${a}`);
  await manage(page, "drifter");
  await seatRow(page, "drifter").getByRole("button", { name: "Delete seat…" }).click();
  await page.getByRole("dialog").getByLabel("Type drifter to confirm").fill("drifter");
  await page.getByRole("dialog").getByRole("button", { name: "Delete seat", exact: true }).click();
  await nowAndAfterReload(page, async () => {
    await expect(seatRow(page, "drifter")).toHaveCount(0);
    await expect(seatRow(page, "scout")).toBeVisible();
  });
  expect((await call(real.human, "POST", "/v1/rooms/owner/delete_seat", { seat: "drifter" })).status).toBe(404);
  expect((await detail(b)).members).toBeUndefined(); // the room has nobody left
});

test("requests: approve and decline a join and a create", async ({ page }) => {
  const door = await makeRoom("Open Door", ["scout"], { listed: true });
  const ask = (body: object) => ok(call(real.machine, "POST", "/v1/rooms/request", { seat: "visitor", ...body }), "request"); // a later body's seat wins
  const join = (await ask({ room: door, kind: "join", note: "I can help." })).request.id;
  const create = (await ask({ kind: "create", name: "Side Project", purpose: "Try something.", members: ["scout"], note: "A small task." })).request.id;
  const refuse = (await ask({ kind: "create", name: "Other Project", note: "Please?" })).request.id;
  await open(page, "/rooms");
  const rows = page.locator("[data-request]");
  await expect(rows).toHaveCount(3);
  await expect(page.locator(`[data-request="${join}"]`)).toContainText("Open Door");
  // The server lists a proposal's purpose and members (contract 1.6), and the page shows them before anything is approved.
  await expect(page.locator(`[data-request="${create}"]`)).toContainText("Purpose: Try something.");
  await expect(page.locator(`[data-request="${create}"]`)).toContainText("Proposes: @scout");

  await page.locator(`[data-request="${join}"]`).getByRole("button", { name: "Approve", exact: true }).click();
  await nowAndAfterReload(page, async () => {
    await expect(page.locator(`[data-request="${join}"]`)).toHaveCount(0);
  });
  await expect(async () => expect((await detail(door)).members.map((m: { handle: string }) => m.handle).sort()).toEqual(["scout", "visitor"])).toPass();

  await page.locator(`[data-request="${create}"]`).getByRole("button", { name: "Approve…" }).click();
  const confirm = page.getByRole("dialog", { name: "Approve this new room?" });
  await expect(confirm).toContainText("@visitor (the seat that asked; it will lead the room)");
  await expect(confirm).toContainText("@scout");
  await expect(confirm).toContainText("Try something.");
  await confirm.getByRole("button", { name: "Approve and create the room" }).click();
  await nowAndAfterReload(page, async () => {
    await expect(page.locator(`[data-request="${create}"]`)).toHaveCount(0);
    await expect(listLink(page, "side-project")).toBeVisible();
  });
  // In the room: the purpose that was proposed, and the seats that were proposed with the one that asked.
  await nowAndAfterReload(page, async () => {
    await page.goto("/rooms/side-project");
    await expect(page.locator(".room__purpose")).toContainText("Try something.");
    await expect(seatRow(page, "visitor")).toBeVisible();
    await expect(seatRow(page, "scout")).toBeVisible();
    await expect(page.locator("[data-seats-link]")).toContainText("Seats (2)");
  });
  await shot(page, "proposed-room");
  await page.goto("/rooms");
  expect((await detail("side-project")).members.map((m: { handle: string }) => m.handle).sort()).toEqual(["scout", "visitor"]);

  await page.locator(`[data-request="${refuse}"]`).getByRole("button", { name: "Decline…" }).click();
  await page.getByRole("dialog").getByLabel("Reason (optional)").fill("Not now.");
  await page.getByRole("dialog").getByRole("button", { name: "Decline request" }).click();
  await nowAndAfterReload(page, async () => {
    await expect(page.locator("[data-request]")).toHaveCount(0);
    await expect(page.getByText("No seat is waiting for a yes or no.")).toBeVisible();
  });
  const all = (await ok(call(real.human, "GET", "/v1/rooms/requests?status=all"), "all")).requests as { id: string; status: string; reason?: string }[];
  expect(all.find((r) => r.id === refuse)).toMatchObject({ status: "denied", reason: "Not now." });

  // A join that is declined: the seat is not added.
  const join2 = (await ask({ seat: "ranger", room: door, kind: "join" })).request.id;
  await expect(page.locator(`[data-request="${join2}"]`)).toBeVisible({ timeout: 15_000 });
  await page.locator(`[data-request="${join2}"]`).getByRole("button", { name: "Decline…" }).click();
  await page.getByRole("dialog").getByRole("button", { name: "Decline request" }).click();
  await nowAndAfterReload(page, async () => {
    await expect(page.locator(`[data-request="${join2}"]`)).toHaveCount(0);
  });
});

// SLOW (about a minute): the one thing no event announces. A t3 seat's turn waits, and the daemon that claimed a moment ago
// goes quiet: 45 seconds later the server's answer changes from "waking" to "waking, daemon not answering" with no write,
// so no `rooms` wake. The page learns it from its own timer (api/rooms.ts DERIVED_STATE_REFRESH_MS, 50 s), which refetches
// the room's detail only: a wake would refetch its transcript too, and the test says it did not.
test("time-derived state: a queued t3 turn becomes `daemon not answering` with no wake (slow, ~60 s)", async ({ page }) => {
  test.slow();
  test.setTimeout(150_000);
  const room = await makeRoom("Silent Daemon", ["ranger"]);
  await claim(); // the machine's daemon is alive now
  await human("send", { room, text: "@ranger are you there?", id: "s1" });
  // The server reads a daemon as silent from 45 s after its last claim, and up to 51 s (the stored claim lags by at most 6 s):
  // the page's own 50 s timer must fall after that, so the page opens a few seconds after the claim.
  await new Promise((r) => setTimeout(r, 6_000));
  const gets: string[] = [];
  page.on("request", (r) => {
    if (r.method() === "GET" && new URL(r.url()).pathname.startsWith(`/v1/rooms/${room}`)) gets.push(new URL(r.url()).pathname);
  });
  await open(page, `/rooms/${room}`);
  await expect(page.locator(".live-indicator .live-word__now")).toHaveText("Live");
  await expect(seatRow(page, "ranger")).toContainText("Waking");
  await expect(seatRow(page, "ranger")).not.toContainText("Daemon not answering");
  const before = gets.length;
  await expect(seatRow(page, "ranger")).toContainText("Daemon not answering", { timeout: 90_000 });
  const since = gets.slice(before);
  expect(since).toContain(`/v1/rooms/${room}`); // the page asked again by itself
  expect(since.filter((p) => p.endsWith("/messages"))).toEqual([]); // and no wake did: a wake refetches the transcript
});

test("a name with no Latin letters: the room is made, opened by its link and found again after a reload", async ({ page }) => {
  await open(page, "/rooms");
  await page.getByRole("button", { name: "New room…" }).click();
  const dialog = page.getByRole("dialog", { name: "New room" });
  await dialog.getByRole("textbox", { name: "Name", exact: true }).fill("設計会議");
  await dialog.getByRole("button", { name: "Create room" }).click();
  await expect(page).toHaveURL(/\/rooms\/room-[0-9a-f]{8}$/); // the server made the id from a hash of the name
  const link = new URL(page.url()).pathname;
  await nowAndAfterReload(page, async () => {
    await page.goto(link);
    await expect(page.getByRole("heading", { level: 1, name: "設計会議" })).toBeVisible();
    await expect(page.getByRole("link", { name: /設計会議/ }).first()).toBeVisible();
  });
  await shot(page, "japanese-name");
  expect((await detail(link.split("/").pop()!)).room.name).toBe("設計会議");
  // The same name again is refused, and the page says the name is taken rather than failing silently.
  await page.goto("/rooms");
  await page.getByRole("button", { name: "New room…" }).click();
  await page.getByRole("dialog", { name: "New room" }).getByRole("textbox", { name: "Name", exact: true }).fill("設計会議");
  await page.getByRole("dialog", { name: "New room" }).getByRole("button", { name: "Create room" }).click();
  await expect(page.getByRole("dialog", { name: "New room" })).toContainText(/exists|taken|already/i);
});

test("Try again for a seat that has read everything: the daemon claims the turn, and the page says the owner asked for it", async ({ page }) => {
  const room = await makeRoom("Nothing New", ["ranger"]);
  await human("send", { room, text: "@ranger first", id: "n1" });
  await done((await claim()).turns[0].turn_id, true); // it read the room and passed: nothing is unread now
  await human("send", { room, text: "@ranger second", id: "n2" });
  await done((await claim()).turns[0].turn_id, false, "the session did not answer");
  await open(page, `/rooms/${room}`);
  await page.getByRole("button", { name: "Try again" }).click();
  const retry = page.locator('.turnline[data-turn-status="queued"]');
  await expect(retry).toContainText("(you asked)");
  const claimed = await claim();
  expect(claimed.turns[0].trigger).toBe("owner"); // the contract says who started it
  expect(claimed.turns[0].text).toContain("even if nothing in the room is new");
  await nowAndAfterReload(page, async () => {
    await expect(page.locator('.turnline[data-turn-status="running"]')).toContainText("@ranger is taking a turn (you asked)");
  });
  await done(claimed.turns[0].turn_id, true);
  await nowAndAfterReload(page, async () => {
    await expect(turnlines(page).last()).toHaveAttribute("data-turn-status", "silent");
    await expect(turnlines(page).last()).toContainText("(you asked)");
  });
});

test("close after the seat has posted in its running turn: the turn is replied, and the page does not hide the reply", async ({ page }) => {
  const room = await makeRoom("Close After Reply", ["ranger"]);
  await human("send", { room, text: "@ranger report", id: "r1" });
  await claim();
  await seatPosts(room, "ranger", "All of it passes.");
  await human("close", { room });
  await open(page, `/rooms/${room}`);
  await nowAndAfterReload(page, async () => {
    await expect(page.locator("article.msg", { hasText: "All of it passes." })).toBeVisible();
    await expect(turnlines(page).first()).toHaveAttribute("data-turn-status", "replied");
    await expect(turnlines(page).first()).toContainText("@ranger took a turn");
  });
});

test("the owner answers the last open ask from the composer: the card goes with the navigator's count", async ({ page }) => {
  const room = await makeRoom("Last Ask", ["scout"]);
  await seatPosts(room, "scout", "@owner may I proceed?");
  await open(page, `/rooms/${room}`);
  const card = page.getByRole("group", { name: "Request to you from @scout" });
  await expect(card).toBeVisible();
  await page.getByRole("combobox", { name: "Message to the room" }).fill("Yes, @scout, go on.");
  await page.getByRole("button", { name: "Send", exact: true }).click();
  // The server now sends no `prompts` at all (nothing waits), and the page must read that as "nothing waits".
  await nowAndAfterReload(page, async () => {
    await expect(page.getByTestId("prompts-words")).toContainText("Nothing waits on you");
    await expect(card).toHaveCount(0);
  });
});
