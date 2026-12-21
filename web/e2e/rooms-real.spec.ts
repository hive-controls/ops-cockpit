// The chatrooms screen against the REAL ops-cockpit server over a temporary database: no /v1 request is mocked, the
// page's event stream is the server's own.
//
// The server is a normal build of this repository (it advertises `rooms.owner` and serves every owner action); the
// binary lives in the test's temp directory.
//
// A person is a signed-in session (the login secret of this server only); a seat is a machine token of this
// server's database, used over plain HTTP as the kit's daemon and agents do. No credential is a literal here.
import { randomBytes } from "node:crypto";
import { join } from "node:path";
import { expect, test, type Page } from "@playwright/test";
import { FakeRooms } from "../tests/fakeRooms";
import { differences, runScenario, SCENARIO_MACHINE, type Send } from "../tests/roomsScenario";
import { mkdirSync } from "node:fs";
import { grantClipboard, origin, serverAt, watchCsp } from "./harness";
import { call, ok, startReal, type Real } from "./realServer";

const SHOTS = process.env.COCKPIT_SCREENSHOT_DIR;
if (SHOTS) mkdirSync(SHOTS, { recursive: true });

const PORT = 5; // not one of the config's servers: this file owns ports 5 and 6 (harness.ts origin)

test.use(serverAt(PORT));
test.describe.configure({ mode: "serial" });

let real: Real;
test.beforeAll(async () => {
  test.setTimeout(240_000);
  real = await startReal(origin(PORT));
});
test.afterAll(async () => {
  await real?.stop();
});

const takeSeat = (handle: string, wake: "poll" | "t3" = "poll") =>
  ok(call(real.machine, "POST", "/v1/rooms/seats/take", { handle, repo: `repo-${handle}`, machine_id: SCENARIO_MACHINE, runtime: "claude", session_id: `session-${handle}`, wake_kind: wake, ...(wake === "t3" ? { wake_address: `thread-${handle}` } : {}) }), `take ${handle}`);
const seatSays = (room: string, seat: string, text: string, id = `${seat}-${randomBytes(4).toString("hex")}`) => ok(call(real.machine, "POST", "/v1/rooms/post", { room, seat, id, text, doing: "working on it" }), `post as ${seat}`);
const ownerSays = (room: string, text: string, id = `o-${randomBytes(4).toString("hex")}`) => ok(call(real.human, "POST", "/v1/rooms/owner/send", { room, text, id }), "owner send");

async function openAs(page: Page, path: string) {
  await page.context().addCookies(real.cookies);
  await page.goto(path);
}

test("a person creates a room, adds a seat, sends a mention, sees the turn, and the seat's reply arrives live; an older transcript pages back", async ({ page }) => {
  test.setTimeout(180_000);
  await page.setViewportSize({ width: 1440, height: 900 }); // the room list beside the room, as on a desktop
  const csp = await watchCsp(page);
  await takeSeat("scout");

  // The page, signed in. Rooms is offered and so are its owner controls (this build advertises rooms.owner).
  await openAs(page, "/rooms");
  await expect(page.getByRole("heading", { level: 1, name: "Rooms" })).toBeVisible();
  await expect(page.getByText("No rooms yet")).toBeVisible();
  await expect(page.getByRole("button", { name: "New room…" })).toBeVisible();

  // Create: a room appears in the list and is opened.
  await page.getByRole("button", { name: "New room…" }).click();
  const dialog = page.getByRole("dialog", { name: "New room" });
  await dialog.getByRole("textbox", { name: "Name", exact: true }).fill("Release check");
  await dialog.getByRole("textbox", { name: "Purpose (optional)" }).fill("Check the notes before the release.");
  await dialog.getByRole("button", { name: "Create room" }).click();
  await expect(page).toHaveURL(/\/rooms\/release-check/);
  await expect(page.getByRole("heading", { level: 1, name: "Release check" })).toBeVisible();
  await expect(page.getByRole("navigation", { name: "Rooms", exact: true }).getByRole("link", { name: /Release check/ })).toBeVisible();

  // Add the seat: it is in the roster, idle, with no wake yet.
  await page.getByRole("button", { name: "Add seat…" }).click();
  await page.getByRole("dialog").getByRole("combobox", { name: "Seat handle" }).fill("scout");
  await page.getByRole("dialog").getByRole("button", { name: "Add seat", exact: true }).click();
  const seat = page.locator('[data-seat="scout"]');
  await expect(seat).toBeVisible();
  await expect(seat).toContainText("Idle");

  // Send a message that mentions it: the effect line says whose turn it starts, the turn shows, the seat is waking.
  await page.evaluate(() => ((window as unknown as { __kept: number }).__kept = 1)); // a reload would lose this
  const box = page.getByRole("combobox", { name: "Message to the room" });
  await box.fill("@scout please read the release notes");
  await expect(page.locator(".composer__effect")).toContainText("scout");
  await page.getByRole("button", { name: "Send", exact: true }).click();
  await expect(page.locator("article.msg", { hasText: "please read the release notes" })).toBeVisible();
  await expect(page.locator(".turnline", { hasText: "scout" })).toBeVisible();
  await expect(seat).toContainText("Waking");

  // The seat answers over HTTP; the page was not reloaded and shows it, and the seat is idle again. The page is following
  // the server's own event stream (its indicator says Live), so the reply comes by a `rooms` wake, not by a timer.
  await expect(page.locator(".live-indicator .live-word__now")).toHaveText("Live");
  await seatSays("release-check", "scout", "Read them. Section two has a wrong date.");
  await expect(page.locator("article.msg", { hasText: "Section two has a wrong date." })).toBeVisible({ timeout: 15_000 });
  await expect(seat).toContainText("Idle", { timeout: 15_000 });
  expect(await page.evaluate(() => (window as unknown as { __kept?: number }).__kept)).toBe(1);

  if (SHOTS) {
    await page.setViewportSize({ width: 1440, height: 900 });
    await page.evaluate(() => window.scrollTo(0, 0));
    await page.screenshot({ path: join(SHOTS, "room-real-server.desktop.light.png") });
  }

  // The server agrees with what the page shows.
  const detail = await ok(call(real.human, "GET", "/v1/rooms/release-check"), "detail");
  expect(detail.members.map((m: { handle: string }) => m.handle)).toEqual(["scout"]);
  expect(detail.last_seq).toBe(3); // the message, the line that says the seat was woken, the reply

  // Paging back through more than one page: 260 messages is the newest 50, then 200, then the last 10.
  await ok(call(real.human, "POST", "/v1/rooms/owner/create", { name: "Archive", members: ["scout"] }), "create archive");
  for (let i = 1; i <= 260; i++) await ownerSays("archive", `archive message number ${i}`, `bulk-${i}`);
  await page.goto("/rooms/archive");
  await expect(page.locator("article.msg").last()).toContainText("archive message number 260");
  expect(await page.locator("article.msg").count()).toBe(50);
  const earlier = page.getByRole("button", { name: "Load earlier messages" });
  await earlier.click();
  await expect(page.locator("article.msg")).toHaveCount(250);
  await expect(page.locator("#seq-211")).toBeAttached(); // the first message of the second page is where it belongs
  await earlier.click();
  await expect(page.locator("article.msg")).toHaveCount(260);
  await expect(earlier).toHaveCount(0);
  await expect(page.locator("article.msg").first()).toContainText("archive message number 1");

  expect(await csp.violations()).toEqual([]);
});

test("invites and the lead: approved in the browser, a start line copied and accepted, a question to the lead passed on and answered, the lead taken, given back and muted, a failed daemon start", async ({ page, context }) => {
  test.setTimeout(180_000);
  await page.setViewportSize({ width: 1440, height: 900 }); // the seats and invites beside the room, as on a desktop
  await grantClipboard(context);
  const csp = await watchCsp(page);
  const clipboard = () => page.evaluate(() => navigator.clipboard.readText());
  const line = (seat: string, code: string) => `Join room invite-check as @${seat}: call room_manage(action="accept", code="${code}") and follow its NEXT line.`;
  await takeSeat("lead-k");
  await takeSeat("member-m");
  // The machine's daemon, as a real one would: it starts sessions, in one repo (contract 1.7 start_sessions).
  const claim = () => ok(call(real.machine, "POST", "/v1/rooms/relay/claim", { label: "e2e daemon", machine_id: SCENARIO_MACHINE, relay_started_at: "2026-12-17T00:00:00Z", repos: ["repo-auto"], runtimes: [], start_sessions: true }), "claim");
  await claim();
  await ok(call(real.machine, "POST", "/v1/rooms/request", { seat: "lead-k", kind: "create", name: "Invite check", purpose: "Try the invites.", members: ["member-m"], invites: [
    { seat: "helper-h", brief: "Read the notes." },
    { seat: "auto-j", brief: "Build it.", repo: "repo-auto", auto_start: true, provider: "prov-x", model: "model-y" },
  ] }), "request");

  // One approval in the browser: it says who leads and that opskit starts one agent; the CLI cannot approve that one.
  await openAs(page, "/rooms");
  await page.getByRole("listitem").filter({ hasText: "@lead-k proposes a new room: Invite check" }).getByRole("button", { name: "Approve…" }).click();
  const dlg = page.getByRole("dialog", { name: "Approve this new room?" });
  await expect(dlg).toContainText("@lead-k (the seat that asked; it will lead the room)");
  await expect(dlg).toContainText(`opskit on ${SCENARIO_MACHINE} will start this agent (prov-x model-y).`);
  await expect(dlg).toContainText("Only here: a start by opskit is approved in the browser.");
  await dlg.getByRole("button", { name: "Approve and create the room" }).click();
  await expect(dlg).toBeHidden();
  await page.goto("/rooms/invite-check");
  await expect(page.getByTestId("room-lead")).toHaveText("Lead @lead-k");
  const detail = await ok(call(real.human, "GET", "/v1/rooms/invite-check"), "detail");
  const idOf = (seat: string) => String(detail.invites.find((i: { seat: string }) => i.seat === seat).id);

  // Copy a start line: the code is fetched then and is nowhere on the page; a session accepts it with a raw request.
  const helper = page.locator(`[data-invite="${idOf("helper-h")}"]`);
  await helper.getByRole("button", { name: "Copy start line" }).click();
  await expect.poll(clipboard).toMatch(/^Join room invite-check as @helper-h: call room_manage\(action="accept", code="[^"]+"\) and follow its NEXT line\.$/);
  const code = /code="([^"]+)"/.exec(await clipboard())![1]!;
  expect(await page.content()).not.toContain(code);
  const accepted = await ok(call(real.machine, "POST", "/v1/rooms/seats/accept", { code, machine_id: SCENARIO_MACHINE, repo: "repo-helper", runtime: "claude", session_id: "session-helper-h", wake_kind: "poll" }), "accept");
  expect(accepted.seat.handle).toBe("helper-h");
  await expect(page.locator('[data-seat="helper-h"]')).toBeVisible({ timeout: 15_000 });
  await expect(helper).toBeHidden();

  // The daemon start: handed out to the claim, reported failed; the row says why, and its line still works.
  const handed = await claim();
  const start = (handed.starts ?? []).find((x: { seat: string }) => x.seat === "auto-j");
  expect(start?.invite).toBe(idOf("auto-j"));
  await ok(call(real.machine, "POST", "/v1/rooms/relay/started", { invite: start.invite, machine_id: SCENARIO_MACHINE, ok: false, reason: "no T3 project for repo-auto" }), "started");
  const auto = page.locator(`[data-invite="${start.invite}"]`);
  await expect(auto.locator(".invite-failed")).toContainText("no T3 project for repo-auto", { timeout: 15_000 });
  await auto.getByRole("button", { name: "Copy start line" }).click();
  await expect.poll(clipboard).toBe(line("auto-j", start.code));

  // A member's question goes to the lead; the lead passes it on; the owner's answer reaches the member.
  const asked = (await seatSays("invite-check", "member-m", "@owner may I merge the notes?")).seq as number;
  await expect(page.locator(`#seq-${asked}`)).toContainText("to the lead @lead-k", { timeout: 15_000 });
  await expect(page.locator(`#seq-${asked} [data-prompt-seq]`)).toHaveCount(0);
  await expect(page.locator(`#seq-${asked} .ask-state`)).toHaveCount(0);
  const fwd = (await ok(call(real.machine, "POST", "/v1/rooms/post", { room: "invite-check", seat: "lead-k", id: "fwd-1", text: "The owner should decide this.", forward: asked }), "forward")).seq as number;
  const passed = page.locator(`#seq-${fwd}`);
  await expect(passed).toContainText(`Passes on a question from @member-m (#${asked}):`, { timeout: 15_000 });
  await expect(passed).toContainText("may I merge the notes?");
  await expect(passed).toContainText("Your answer to @lead-k also reaches @member-m.");
  const box = page.getByRole("combobox", { name: "Message to the room" });
  await box.fill("@lead-k yes, merge them.");
  await page.getByRole("button", { name: "Send", exact: true }).click();
  await expect(passed.locator("[data-prompt-seq]")).toHaveCount(0, { timeout: 15_000 });
  await expect(page.locator('[data-seat="member-m"]')).toContainText("Waking");
  // The question ended with its forward; the open page says nothing about it that is no longer true.
  await expect(page.locator(`#seq-${asked} .ask-state`)).toHaveCount(0);

  // Take the lead and give it back.
  await page.getByRole("button", { name: "Take the lead" }).click();
  await expect(page.getByTestId("room-lead")).toHaveText("You lead (deliberately wrong, to prove the artefact upload; reverted next)");
  const leadRow = page.locator('[data-seat="lead-k"]');
  await leadRow.getByRole("button", { name: /Manage/ }).click();
  await leadRow.getByRole("button", { name: "Make lead" }).click();
  await expect(page.getByTestId("room-lead")).toHaveText("Lead @lead-k");

  // Muting the lead brings its open question to the owner. The member first ends the turn the owner's answer gave it: an
  // ask posted during a turn the owner caused goes to the owner, not the lead.
  await seatSays("invite-check", "member-m", "Merged.");
  // The lead answers a question itself: the server ends it, and the open page, never reloaded, is never wrong about it.
  const mine = (await seatSays("invite-check", "member-m", "@owner may I tag it?")).seq as number;
  await expect(page.locator(`#seq-${mine}`)).toContainText("to the lead @lead-k", { timeout: 15_000 });
  const answer = (await seatSays("invite-check", "lead-k", "@member-m yes, tag it.")).seq as number;
  await expect(page.locator(`#seq-${answer}`)).toBeVisible({ timeout: 15_000 });
  const ended = await ok(call(real.human, "GET", "/v1/rooms/invite-check/messages?since_seq=0&limit=200"), "messages");
  expect(ended.messages.find((m: { seq: number }) => m.seq === mine).ask).toBe("answered");
  await expect(page.locator(`#seq-${mine} .ask-state`)).toHaveCount(0);
  await expect(page.locator(`#seq-${mine} [data-prompt-seq]`)).toHaveCount(0);
  await seatSays("invite-check", "member-m", "Tagged.");
  const again = (await seatSays("invite-check", "member-m", "@owner and the changelog too?")).seq as number;
  await expect(page.locator(`#seq-${again}`)).toContainText("to the lead @lead-k", { timeout: 15_000 });
  const mute = leadRow.getByRole("button", { name: "Mute", exact: true });
  await expect(mute).toBeVisible(); // the seat's controls are still open from Make lead
  await expect(leadRow).toContainText("Its open questions come to you.");
  await mute.click();
  await expect(page.locator(`#seq-${again} [data-prompt-seq]`)).toHaveCount(1, { timeout: 15_000 });

  if (SHOTS) {
    await page.setViewportSize({ width: 1440, height: 900 });
    await page.screenshot({ path: join(SHOTS, "invites-real-server.desktop.light.png") });
  }
  expect(await csp.violations()).toEqual([]);
});

test("the fake rooms server answers the same requests as the real one: same statuses, same fields, same states", async () => {
  test.setTimeout(240_000);
  const second = await startReal(origin(PORT + 1)); // a clean database: the script starts from no rooms and no seats
  try {
    const viaHttp: Send = async (as, method, path, body) => {
      const r = await call(as === "human" ? second.human : second.machine, method, path, body);
      return { status: r.status, json: r.json };
    };
    const fake = new FakeRooms();
    fake.invitesOffered = true; // this build is contract 1.7 and advertises rooms.invites
    const viaFake: Send = async (_as, method, path, body) => {
      const r = await fake.handle(method, path, body === undefined ? undefined : JSON.stringify(body));
      return { status: r ? (r.status ?? 200) : 404, json: r?.json ?? {} };
    };
    const real = await runScenario(viaHttp);
    const fakes = await runScenario(viaFake);
    expect(real.length).toBe(fakes.length);
    expect(differences(real, fakes)).toEqual([]);
  } finally {
    await second.stop();
  }
});
