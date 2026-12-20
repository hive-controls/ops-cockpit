// Invites and the room lead (contract 1.7, rooms.invites) in a real browser against the real server's page and CSP:
// the approval, a room with its lead, invites and a forwarded question, and the Invite form, at a desktop and a phone
// width in both colour schemes, for axe and sideways scroll; and the invite and copy flows by keyboard alone. The rooms
// API is the fake in tests/fakeRooms.ts, so none of this proves anything about the real rooms server. With
// COCKPIT_SCREENSHOT_DIR set it also writes screenshots.
import AxeBuilder from "@axe-core/playwright";
import { expect, test, type Page } from "@playwright/test";
import { mkdirSync } from "node:fs";
import { join } from "node:path";
import { exampleRooms, fakeInviteId, type FakeRooms } from "../tests/fakeRooms";
import { FIXTURE_MARKER } from "../tests/fixtures";
import { grantClipboard, watchCsp } from "./harness";
import { mockRooms, ROOMS_INVITES_META } from "./roomsMock";

const SHOTS = process.env.COCKPIT_SCREENSHOT_DIR;
if (SHOTS) mkdirSync(SHOTS, { recursive: true });

const REL = `${FIXTURE_MARKER}-release-review`;
const SIZES = { desktop: { width: 1440, height: 900 }, phone: { width: 360, height: 740 } } as const;
type Size = keyof typeof SIZES;

/** A 1.7 world: alpha leads the release room; an open invite, a failed daemon start, and gamma's question forwarded by alpha. */
function inviteWorld(): FakeRooms {
  const f = exampleRooms();
  f.invitesOffered = true;
  f.rooms.get(REL)!.lead = "alpha";
  f.startMachines.set("build-host", ["example-app"]);
  const post = (body: object) => void f.handle("POST", "/v1/rooms/post", JSON.stringify({ room: REL, ...body }));
  const owner = (action: string, body: object) => void f.handle("POST", `/v1/rooms/owner/${action}`, JSON.stringify(body));
  owner("invite", { room: REL, invites: [{ seat: "helper", brief: "Check the changelog against the notes.", machine_id: "workstation-b", repo: "example-lib" }] });
  owner("invite", { room: REL, invites: [{ seat: "builder", brief: "Build the release candidate.", machine_id: "build-host", repo: "example-app", auto_start: true, provider: "prov-x", model: "model-x" }] });
  f.startResult(fakeInviteId(2), false, "the daemon found no T3 project for example-app");
  f.seats.get("gamma")!.wake_kind = "poll";
  post({ seat: "gamma", id: "g1", text: "@owner may I drop the old flag from the migration guide?" });
  const asked = f.rooms.get(REL)!.messages.filter((m) => m.author === "gamma").at(-1)!.seq;
  post({ seat: "alpha", id: "a1", text: "This changes what users read; the owner should decide.", forward: asked });
  return f;
}

/** A create request from gamma that makes it the lead, with one agent its machine's daemon starts and one started by hand. */
function approvalWorld(): FakeRooms {
  const f = inviteWorld();
  f.requests.length = 0;
  void f.handle("POST", "/v1/rooms/request", JSON.stringify({ seat: "gamma", kind: "create", name: "Auth refactor", purpose: "Split the auth module in two.", members: ["beta"], invites: [
    { seat: "impl-a", brief: "Move the token code into its own package.", repo: "example-app", auto_start: true, provider: "prov-x", model: "model-q" },
    { seat: "impl-b", brief: "Write the tests for both halves.", machine_id: "workstation-a", repo: "example-app" },
  ] }));
  return f;
}

interface State { id: string; path: string; world: () => FakeRooms; ready: (p: Page) => Promise<unknown> }
const room = async (p: Page) => {
  await p.getByRole("heading", { level: 1, name: "Release review" }).waitFor();
  await p.getByRole("list", { name: "Messages, oldest first" }).waitFor();
};
const STATES: State[] = [
  {
    id: "invites-approval",
    path: "/rooms",
    world: approvalWorld,
    ready: async (p) => {
      await p.getByRole("button", { name: "Approve…" }).click();
      await p.getByRole("dialog", { name: "Approve this new room?" }).waitFor();
    },
  },
  // On a phone the seats are their own tab: the invites are there, the forwarded question in the room tab.
  { id: "invites-room", path: `/rooms/${REL}?seats=1`, world: inviteWorld, ready: async (p) => (await p.getByRole("list", { name: "Invites" }).waitFor(), await p.getByRole("list", { name: "Invites" }).scrollIntoViewIfNeeded()) },
  {
    id: "invites-forwarded",
    path: `/rooms/${REL}`,
    world: inviteWorld,
    ready: async (p) => {
      await room(p);
      await p.getByText(/Passes on a question from @gamma/).scrollIntoViewIfNeeded();
    },
  },
  {
    id: "invites-form",
    path: `/rooms/${REL}?seats=1`,
    world: inviteWorld,
    ready: async (p) => {
      await p.getByRole("button", { name: "Invite…" }).click();
      await p.getByRole("dialog", { name: "Invite an agent" }).waitFor();
    },
  },
];

async function open(page: Page, s: State, scheme: "light" | "dark", size: Size) {
  await page.setViewportSize(SIZES[size]);
  await page.emulateMedia({ colorScheme: scheme });
  const fake = s.world();
  await mockRooms(page, fake, ROOMS_INVITES_META);
  await page.goto(s.path);
  await s.ready(page);
  await page.waitForTimeout(200);
  return fake;
}

for (const size of Object.keys(SIZES) as Size[]) {
  for (const scheme of ["light", "dark"] as const) {
    for (const s of STATES) {
      test(`invites: axe and layout, ${s.id}, ${size}, ${scheme}: no serious violation, no CSP violation, no sideways page scroll`, async ({ page }) => {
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

test("by keyboard alone: invite an agent, copy its start line (fetched then, never on the page), revoke it", async ({ page, context }) => {
  await grantClipboard(context);
  const fake = inviteWorld();
  await page.setViewportSize(SIZES.desktop);
  await mockRooms(page, fake, ROOMS_INVITES_META);
  await page.goto(`/rooms/${REL}`);
  await room(page);
  const invite = page.getByRole("button", { name: "Invite…" });
  await invite.focus();
  await page.keyboard.press("Enter");
  const dlg = page.getByRole("dialog", { name: "Invite an agent" });
  await expect(dlg.getByRole("button", { name: "Close" })).toBeFocused(); // the dialog's first control
  await page.keyboard.press("Tab");
  await expect(dlg.getByLabel("Name (seat handle)")).toBeFocused();
  await page.keyboard.type("runner");
  await page.keyboard.press("Tab");
  await page.keyboard.type("Run the release checks.");
  await page.keyboard.press("Tab");
  await page.keyboard.type("workstation-b");
  await dlg.getByLabel("Repo (optional)").focus();
  await page.keyboard.type("example-lib");
  await page.keyboard.press("Enter");
  await expect(dlg).toBeHidden();
  const row = page.locator(`[data-invite="${fakeInviteId(3)}"]`);
  await expect(row).toContainText("@runner");
  const code = fake.invites.find((i) => i.id === fakeInviteId(3))!.code;
  expect(await page.content()).not.toContain(code);
  expect(fake.log.filter((l) => l.startsWith("ACTION show_invite"))).toEqual([]);
  await row.getByRole("button", { name: "Copy start line" }).focus();
  await page.keyboard.press("Enter");
  await expect.poll(() => page.evaluate(() => navigator.clipboard.readText())).toBe(`Join room ${REL} as @runner: call room_manage(action="accept", code="${code}") and follow its NEXT line.`);
  expect(await page.content()).not.toContain(code);
  await row.getByRole("button", { name: "Revoke", exact: true }).focus();
  await page.keyboard.press("Enter");
  await page.keyboard.press("Enter");
  await expect(row).toBeHidden();
  expect(fake.invites.find((i) => i.id === fakeInviteId(3))!.status).toBe("revoked");
});

test("by keyboard alone: approve a proposal with invites in one step, and the asker leads the new room", async ({ page }) => {
  const fake = approvalWorld();
  await page.setViewportSize(SIZES.phone);
  await mockRooms(page, fake, ROOMS_INVITES_META);
  await page.goto("/rooms");
  const open = page.getByRole("button", { name: "Approve…" });
  await open.focus();
  await page.keyboard.press("Enter");
  const dlg = page.getByRole("dialog", { name: "Approve this new room?" });
  await expect(dlg).toContainText("opskit on build-host will start this agent (prov-x model-q).");
  await dlg.getByRole("button", { name: "Approve and create the room" }).focus();
  await page.keyboard.press("Enter");
  await expect(dlg).toBeHidden();
  expect(fake.rooms.get("auth-refactor")?.lead).toBe("gamma");
  await page.goto("/rooms/auth-refactor");
  await expect(page.getByTestId("room-lead")).toContainText("Lead @gamma");
});
