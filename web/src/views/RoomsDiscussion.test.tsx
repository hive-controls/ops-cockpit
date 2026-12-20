// Contract 1.8 on the rooms screen: the owner's @all (rooms.all), shown names (rooms.alias) and timed discussions
// (rooms.discussion). Each control shows only when its capability is advertised, and the screen is as before without it.
// The binding safety rule is tested here too: nothing but a person's click sends `discuss` or an owner message, so a
// discussion that ended because the owner was away stays ended. The server is tests/fakeRooms.ts with its 1.8 parts on.
import { act, fireEvent, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { readdirSync, readFileSync, statSync } from "node:fs";
import { join } from "node:path";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { exampleRooms } from "../../tests/fakeRooms";
import { FIXTURE_MARKER, NOW, metaWith, minutes } from "../../tests/fixtures";
import { FakeEventSource } from "../../tests/network";
import { renderApp } from "../../tests/render";
import { ROOMS_18_META, ROOMS_INVITES_META, roomsNet } from "../../tests/roomsHarness";
import { resetComposerMemory } from "../rooms/Composer";
import { clockWords } from "../rooms/model";
// The rooms view is loaded lazily by the app; loaded here first, so a test whose timers are all fake does not wait on a
// real file read that its fake clock cannot advance.
import "./RoomsView";

const REL = `${FIXTURE_MARKER}-release-review`;
const DOCS = `${FIXTURE_MARKER}-docs-sweep`;
const HOLD = `${FIXTURE_MARKER}-holding`;

afterEach(() => {
  resetComposerMemory();
  vi.unstubAllGlobals();
  vi.useRealTimers();
  window.localStorage.clear();
});

/** The example world on a 1.8 server. */
function world() {
  const fake = exampleRooms();
  fake.invitesOffered = true;
  fake.aliasOffered = true;
  fake.discussionOffered = true;
  return fake;
}
type Net = ReturnType<typeof roomsNet>;
const ownerCalls = (net: Net, action: string) => net.calls.filter((c) => c.method === "POST" && c.url === `/v1/rooms/owner/${action}`);
const bodyOf = (c: { body: string | undefined }) => JSON.parse(c.body ?? "{}") as Record<string, unknown>;
const composer = () => screen.getByRole("combobox", { name: "Message to the room" });
const effect = () => screen.getByTestId("composer-effect");
const seatRow = (h: string) => document.querySelector(`[data-seat="${h}"]`) as HTMLElement;
/** The discussion's compact control next to Send. */
const status = () => screen.queryByTestId("discussion-state");
/** "Start a discussion…" in the room's actions row. */
const startButton = (scope: HTMLElement = document.querySelector(".room__controls") as HTMLElement) => within(scope).queryByRole("button", { name: "Start a discussion…" });
/** Opens the control's dialog: the full text and the controls. */
async function details(u: { click: (e: Element) => Promise<void> }) {
  await u.click(status()!);
  return screen.getByRole("dialog", { name: /^Discussion (on|ended)$/ });
}

// ---- most of the screen: the fixture clock, real timers ---------------------------------------------------------------

describe("with the fixture clock", () => {
  beforeEach(() => {
    FakeEventSource.reset();
    vi.useFakeTimers({ toFake: ["Date"] });
    vi.setSystemTime(NOW);
  });
  const user = () => userEvent.setup({ advanceTimers: vi.advanceTimersByTime });
  const openRoom = async (id = REL, search = "") => {
    renderApp(`/rooms/${id}${search}`);
    await screen.findByRole("heading", { level: 1 });
    await waitFor(() => expect(document.querySelector(".transcript__list, .transcript .state--empty")).not.toBeNull());
  };

  describe("without the 1.8 capabilities the screen is as before", () => {
    it("no discussion control, no shown-name control, the alias as a plain fact, and @all is a name like any other", async () => {
      const fake = world();
      fake.seats.get("alpha")!.alias = "loader";
      fake.rooms.get(REL)!.discussion = { until: NOW + minutes(30), away: NOW + minutes(15), turns: 3 };
      roomsNet(fake, ROOMS_INVITES_META);
      await openRoom(`${REL}`, "?seats=1");
      expect(status()).toBeNull();
      expect(startButton()).toBeNull();
      expect(screen.queryByTestId("room-discussion")).toBeNull();
      expect(seatRow("alpha")).toHaveTextContent("· alias loader");
      expect(seatRow("alpha").querySelector(".seat__shown")).toBeNull();
      await user().click(within(seatRow("alpha")).getByRole("button", { name: /Manage/ }));
      expect(within(seatRow("alpha")).queryByRole("textbox", { name: "Shown name" })).toBeNull();
      fireEvent.change(composer(), { target: { value: "@all please read this " } });
      expect(effect()).toHaveTextContent("No seat will take a turn. @all is not in this room.");
    });
  });

  describe("@all (rooms.all)", () => {
    it("the preview counts the seats it wakes first, then names those it cannot wake", async () => {
      roomsNet(world(), ROOMS_18_META);
      await openRoom();
      fireEvent.change(composer(), { target: { value: "@all please read the notes" } });
      expect(effect().textContent).toMatch(/What sending does: @all wakes 3 seats\. Not woken: @delta \(no session\), @epsilon \(muted\)\./);
      // @here is the same; the explicit mentions it reaches add nothing, and the 8-mention limit does not count it.
      fireEvent.change(composer(), { target: { value: "@here @alpha @ghost hi" } });
      expect(effect()).toHaveTextContent("@here wakes 3 seats. Not woken: @delta (no session), @epsilon (muted). @ghost is not in this room.");
    });

    it("a seat that already has a turn waiting is counted apart, as the server's line counts it", async () => {
      roomsNet(world(), ROOMS_18_META);
      await openRoom(DOCS);
      fireEvent.change(composer(), { target: { value: "@all status?" } });
      expect(effect()).toHaveTextContent("@all wakes 1 seat; 1 already has a turn waiting.");
    });
  });

  describe("shown names (rooms.alias)", () => {
    it("the roster, the transcript and the seat filter show the shown name with the handle", async () => {
      const fake = world();
      fake.seats.get("alpha")!.alias = "loader";
      roomsNet(fake, ROOMS_18_META);
      await openRoom(REL, "?seats=1");
      const row = seatRow("alpha");
      expect(row.querySelector(".seat__shown")).toHaveTextContent("loader");
      expect(row.querySelector(".seat__handle")).toHaveTextContent("@alpha");
      expect(row).toHaveTextContent("Shown as loader; mention it as @alpha.");
      expect(row).not.toHaveTextContent("· alias");
      const head = document.querySelector("#seq-2 .msg__author") as HTMLElement;
      expect(head).toHaveTextContent("loader @alpha");
    expect(head.querySelector(".msg__shown")).toHaveTextContent("loader");
      expect(within(screen.getByRole("form", { name: "Transcript filters" })).getByRole("option", { name: "@alpha (loader)" })).toBeInTheDocument();
    });

    it("typing @ and a shown name says which handle wakes the seat, and the suggestion writes the handle", async () => {
      const fake = world();
      fake.seats.get("alpha")!.alias = "loader";
      roomsNet(fake, ROOMS_18_META);
      await openRoom();
      fireEvent.change(composer(), { target: { value: "@loader please look " } });
      expect(effect()).toHaveTextContent("No seat will take a turn. loader is the shown name of @alpha: write @alpha to wake it.");
      const u = user();
      await u.clear(composer());
      await u.type(composer(), "@loa");
      const option = within(screen.getByRole("listbox", { name: "Seats in this room" })).getByRole("option");
      expect(option).toHaveTextContent("@alpha (shown as loader)");
      await u.keyboard("{Enter}");
      expect(composer()).toHaveValue("@alpha ");
    });

    it("the owner sets and clears a shown name; the server's refusals are shown as they come, with the hint", async () => {
      const fake = world();
      const net = roomsNet(fake, ROOMS_18_META);
      await openRoom(REL, "?seats=1");
      const u = user();
      await u.click(within(seatRow("beta")).getByRole("button", { name: /Manage/ }));
      const box = within(seatRow("beta")).getByRole("textbox", { name: "Shown name" });
      expect(within(seatRow("beta")).getByText("Others see it next to @beta. Only @beta wakes the seat.")).toBeInTheDocument();
      // A name another seat's handle passes for: the server's 409 and its hint.
      await u.type(box, "alpha-2");
      await u.click(within(seatRow("beta")).getByRole("button", { name: "Save name" }));
      const refusal = await within(seatRow("beta")).findByRole("alert");
      expect(refusal).toHaveTextContent("That name cannot be used for this seat. Nothing was changed. the alias alpha-2 passes for @alpha choose a name that does not start with alpha");
      // A reserved name: the server's 400 and its hint.
      await u.clear(box);
      await u.type(box, "owner-helper");
      await u.click(within(seatRow("beta")).getByRole("button", { name: "Save name" }));
      await waitFor(() => expect(within(seatRow("beta")).getByRole("alert")).toHaveTextContent("The server refused (400). Nothing was changed. the alias owner-helper passes for the reserved name owner choose a name that does not start with owner"));
      // A name that is not a handle's form is not sent.
      await u.clear(box);
      await u.type(box, "Docs Reader");
      expect(within(seatRow("beta")).getByRole("button", { name: "Save name" })).toBeDisabled();
      // Set, then clear.
      await u.clear(box);
      await u.type(box, "docs-reader");
      await u.click(within(seatRow("beta")).getByRole("button", { name: "Save name" }));
      await waitFor(() => expect(seatRow("beta").querySelector(".seat__shown")).toHaveTextContent("docs-reader"));
      expect(bodyOf(ownerCalls(net, "set_alias").at(-1)!)).toEqual({ seat: "beta", alias: "docs-reader" });
      expect(await screen.findByText("@beta is now shown as docs-reader (mention it as @beta)")).toBeInTheDocument();
      await u.click(within(seatRow("beta")).getByRole("button", { name: "Clear name" }));
      await waitFor(() => expect(seatRow("beta").querySelector(".seat__shown")).toBeNull());
      expect(bodyOf(ownerCalls(net, "set_alias").at(-1)!)).toEqual({ seat: "beta", alias: "" });
      expect(ownerCalls(net, "set_alias")).toHaveLength(4);
    });
  });

  describe("discussions (rooms.discussion)", () => {
    it("the owner starts one with a confirmation, sees its compact control, changes its end and ends it", async () => {
      const fake = world();
      const net = roomsNet(fake, ROOMS_18_META);
      await openRoom();
      const u = user();
      expect(status()).toBeNull(); // never had one: no control next to Send, only the start in the actions row
      await u.click(startButton()!);
      const dlg = screen.getByRole("dialog", { name: "Start a discussion?" });
      expect(dlg).toHaveTextContent("It is limited so that seats never talk for long without you: it also ends at 60 turns, or after 15 minutes without a message from you here.");
      const length = within(dlg).getByRole("combobox", { name: "How long, from now" });
      expect([...(length as HTMLSelectElement).options].map((o) => o.value)).toEqual(["5", "10", "15", "30", "60", "90", "120"]);
      expect(ownerCalls(net, "discuss")).toHaveLength(0); // opening the dialog sends nothing
      await u.selectOptions(length, "60");
      await u.click(within(dlg).getByRole("button", { name: "Start discussion" }));
      await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
      expect(bodyOf(ownerCalls(net, "discuss")[0]!)).toEqual({ room: REL, minutes: 60 });
      const state = await screen.findByTestId("discussion-state");
      expect(state).toHaveTextContent(`Discussion until ${clockWords(NOW + minutes(60))} · 0/60 turns · ends ${clockWords(NOW + minutes(15))} unless you write`);
      expect(startButton()).toBeNull(); // one is on: the actions row offers no second start
      // The room list marks the room, and the composer says the one thing that matters: how many seats get a turn.
      expect(screen.getAllByTestId("room-discussion").map((e) => e.closest("a")?.getAttribute("data-room-id"))).toEqual([REL]);
      fireEvent.change(composer(), { target: { value: "What do you think?" } });
      expect(effect().textContent?.trim()).toBe("What sending does: Discussion on: 3 seats get a turn.");
      fireEvent.change(composer(), { target: { value: "@beta first, please" } });
      expect(effect().textContent?.trim()).toBe("What sending does: @beta (model-y) takes a turn. Discussion on: 2 other seats also get a turn.");
      // The control opens the rest: the full text and the controls.
      let d = await details(u);
      expect(within(d).getByTestId("discussion-detail")).toHaveTextContent(`Discussion on until ${clockWords(NOW + minutes(60))}. It ends at ${clockWords(NOW + minutes(15))} unless you write here. 0 of 60 turns used.`);
      expect(d).toHaveTextContent("Every message reaches every seat, and a seat replies only when it adds something new. Its turns use no seat turns. Each message you send here counts as you being here for 15 more minutes.");
      // Change the end: a dialog, one click.
      await u.click(within(d).getByRole("button", { name: "Change end…" }));
      const change = screen.getByRole("dialog", { name: "Change when the discussion ends?" });
      expect(change).toHaveTextContent("The 0 turns used so far still count.");
      await u.selectOptions(within(change).getByRole("combobox", { name: "How long, from now" }), "120");
      await u.click(within(change).getByRole("button", { name: "Set the end" }));
      await waitFor(() => expect(screen.getByTestId("discussion-state")).toHaveTextContent(`Discussion until ${clockWords(NOW + minutes(120))}`));
      expect(bodyOf(ownerCalls(net, "discuss")[1]!)).toEqual({ room: REL, minutes: 120 });
      // End it now: the two-step button, then the reason in the owner's words, and a new start offered.
      d = await details(u);
      await u.click(within(d).getByRole("button", { name: "End discussion" }));
      expect(ownerCalls(net, "discuss")).toHaveLength(2); // the first press only arms it
      await u.click(within(d).getByRole("button", { name: "Confirm end" }));
      await waitFor(() => expect(screen.getByTestId("discussion-state")).toHaveTextContent("Discussion ended: turned off"));
      expect(bodyOf(ownerCalls(net, "discuss")[2]!)).toEqual({ room: REL, minutes: 0 });
      d = screen.getByRole("dialog", { name: "Discussion ended" }); // the open dialog now says how it ended
      expect(within(d).getByTestId("discussion-detail")).toHaveTextContent("Discussion ended: you turned it off.");
      expect(within(d).getByRole("button", { name: "Start a discussion…" })).toBeInTheDocument();
      expect(startButton()).not.toBeNull();
      expect(screen.queryByTestId("room-discussion")).toBeNull();
    });

    it("the control's dialog never sends the draft: its submit stays its own", async () => {
      const fake = world();
      fake.rooms.get(REL)!.discussion = { until: NOW + minutes(30), away: NOW + minutes(15), turns: 4 };
      const net = roomsNet(fake, ROOMS_18_META);
      await openRoom();
      const u = user();
      fireEvent.change(composer(), { target: { value: "a draft, not ready" } });
      const d = await details(u);
      await u.click(within(d).getByRole("button", { name: "Change end…" }));
      await u.click(within(screen.getByRole("dialog", { name: "Change when the discussion ends?" })).getByRole("button", { name: "Set the end" }));
      await waitFor(() => expect(ownerCalls(net, "discuss")).toHaveLength(1));
      expect(ownerCalls(net, "send")).toHaveLength(0);
      expect(composer()).toHaveValue("a draft, not ready");
    });

    it.each([
      ["time", "Discussion ended: time up", "Discussion ended: its time was up."],
      ["away", "Discussion ended: you were away", "Discussion ended: you were away for 15 minutes."],
      ["turns", "Discussion ended: 60 turns", "Discussion ended: it reached 60 turns."],
      ["off", "Discussion ended: turned off", "Discussion ended: you turned it off."],
      ["paused", "Discussion ended: room paused", "Discussion ended: the room was paused."],
      ["closed", "Discussion ended: room closed", "Discussion ended: the room was closed."],
    ])("the end reason %s reads in the owner's words", async (reason, label, text) => {
      const fake = world();
      fake.rooms.get(REL)!.discussion = { until: NOW - minutes(5), away: NOW - minutes(20), turns: 12, ended: reason };
      roomsNet(fake, ROOMS_18_META);
      await openRoom();
      expect(screen.getByTestId("discussion-state")).toHaveAccessibleName(label);
      const d = await details(user());
      expect(within(d).getByTestId("discussion-detail")).toHaveTextContent(text);
      expect(within(d).getByRole("button", { name: "Start a discussion…" })).toBeInTheDocument();
      expect(startButton(document.querySelector(".room__controls") as HTMLElement)).not.toBeNull();
    });

    it("a paused room offers no start", async () => {
      roomsNet(world(), ROOMS_18_META);
      await openRoom(HOLD);
      expect(status()).toBeNull(); // paused, never had one: nothing to say and nothing to offer
      expect(startButton()).toBeNull();
    });

    it("a closed room offers no start, and still says how its discussion ended", async () => {
      const fake = world();
      fake.rooms.get(`${FIXTURE_MARKER}-old-sprint`)!.discussion = { until: NOW - minutes(50), away: NOW - minutes(60), turns: 2, ended: "closed" };
      roomsNet(fake, ROOMS_18_META);
      await openRoom(`${FIXTURE_MARKER}-old-sprint`);
      expect(screen.getByTestId("discussion-state")).toHaveTextContent("Discussion ended: room closed");
      const d = await details(user());
      expect(within(d).getByTestId("discussion-detail")).toHaveTextContent("Discussion ended: the room was closed.");
      expect(within(d).getAllByRole("button").map((b) => b.textContent)).toEqual(["Close"]);
      expect(startButton()).toBeNull();
    });

    it("a refusal is shown with the server's hint", async () => {
      const fake = world();
      fake.refuse.set("discuss", { status: 403, json: { error: "a discussion starts in the browser", hint: "sign in to the Cockpit and start or extend it there" } });
      roomsNet(fake, ROOMS_18_META);
      await openRoom();
      const u = user();
      await u.click(startButton()!);
      await u.click(within(screen.getByRole("dialog")).getByRole("button", { name: "Start discussion" }));
      expect(await within(screen.getByRole("dialog")).findByRole("alert")).toHaveTextContent(
        "The server did not take this as you, signed in to this page, so nothing changed. a discussion starts in the browser sign in to the Cockpit and start or extend it there",
      );
      expect(status()).toBeNull(); // nothing on screen changed
    });

    it("a paused room's 409 to a start is shown with its hint", async () => {
      const fake = world();
      roomsNet(fake, ROOMS_18_META);
      await openRoom();
      const u = user();
      await u.click(startButton()!);
      fake.rooms.get(REL)!.status = "paused"; // paused elsewhere while the dialog was open
      await u.click(within(screen.getByRole("dialog")).getByRole("button", { name: "Start discussion" }));
      expect(await within(screen.getByRole("dialog")).findByRole("alert")).toHaveTextContent("This room changed. Review and try again. the room is paused resume it first");
    });

    it("a reader without room controls sees the discussion and no control", async () => {
      const fake = world();
      fake.rooms.get(REL)!.discussion = { until: NOW + minutes(30), away: NOW + minutes(15), turns: 4 };
      roomsNet(fake, metaWith(["stream.typed", "rooms", "rooms.discussion", "rooms.alias"]));
      await openRoom();
      expect(screen.getByTestId("discussion-state")).toHaveTextContent("4/60 turns");
      const d = await details(user());
      expect(within(d).getByTestId("discussion-detail")).toHaveTextContent("4 of 60 turns used.");
      expect(within(d).getAllByRole("button").map((b) => b.textContent)).toEqual(["Close"]);
      expect(startButton()).toBeNull();
    });
  });
});

// ---- the clock runs: every timer is fake, so a test can let 40 minutes pass ----------------------------------------------

describe("while time passes (all timers fake)", () => {
  beforeEach(() => {
    FakeEventSource.reset();
    vi.useFakeTimers();
    vi.setSystemTime(NOW);
  });
  const settle = (ms = 0) => act(() => vi.advanceTimersByTimeAsync(ms));
  async function openRoom(id = REL) {
    renderApp(`/rooms/${id}`);
    for (let i = 0; i < 100 && !document.querySelector(".transcript__list"); i++) await settle(20);
    expect(document.querySelector(".transcript__list")).not.toBeNull();
  }
  const detailGets = (net: Net) => net.calls.filter((c) => c.method === "GET" && c.url.split("?")[0] === `/v1/rooms/${REL}`).length;

  it("the control shows the end the moment it comes, from the clock alone: no reload, and every read still says it is on", async () => {
    const fake = world();
    // away_at falls 10 s after one of the shared clock's 30-second ticks: only a render at that very instant shows the end.
    const away = NOW + minutes(5) + 10_000;
    fake.rooms.get(REL)!.discussion = { until: NOW + minutes(10), away, turns: 7 };
    const net = roomsNet(fake, ROOMS_18_META);
    await openRoom();
    expect(screen.getByTestId("discussion-state")).toHaveTextContent(`Discussion until ${clockWords(NOW + minutes(10))} · 7/60 turns · ends ${clockWords(away)} unless you write`);
    // From here on the server's answers are frozen as they were: whatever the page reads again still says "on", so an
    // end on screen can only come from the page's own clock (the server also derives it on read, but that is not used).
    const room = fake.rooms.get(REL)!;
    net.set(`GET /v1/rooms/${REL}`, { json: fake.detail(room) });
    net.set("GET /v1/rooms", { json: { rooms: [...fake.rooms.values()].filter((r) => r.status !== "closed").map((r) => fake.summary(r)) } });
    const reads = detailGets(net);
    await settle(away - NOW - 1_000);
    expect(screen.getByTestId("discussion-state")).toHaveTextContent("Discussion until"); // a second before away_at
    await settle(1_000 + 100); // just past away_at, well before the shared clock's next 30-second tick
    expect(screen.getByTestId("discussion-state")).toHaveTextContent("Discussion ended: you were away");
    expect(detailGets(net)).toBeGreaterThanOrEqual(reads); // the page may read again; what it read said "on"
    expect(screen.getByTestId("live-region")).toHaveTextContent("Discussion ended: you were away for 15 minutes.");
    expect(screen.queryByTestId("room-discussion")).toBeNull();
  });

  it("SAFETY: no timer, effect, refetch or wake sends `discuss` or an owner message; an away end stays ended", async () => {
    const fake = world();
    fake.rooms.get(REL)!.discussion = { until: NOW + minutes(60), away: NOW + minutes(2), turns: 0 };
    const net = roomsNet(fake, ROOMS_18_META);
    await openRoom();
    // A draft in the composer, as a person who stepped away mid-sentence leaves it.
    fireEvent.change(composer(), { target: { value: "@alpha one more thing" } });
    // Forty minutes pass: the page's clock ticks, the stream wakes the room (a seat posted), queries refetch.
    for (let m = 0; m < 40; m++) {
      await settle(minutes(1));
      if (m % 5 === 0) {
        await fake.handle("POST", "/v1/rooms/post", JSON.stringify({ room: REL, seat: "beta", id: `beta-${m}`, text: `still here ${m}` }));
        await settle(10);
      }
    }
    expect(net.calls.filter((c) => c.method === "POST").map((c) => c.url)).toEqual([]);
    expect(screen.getByTestId("discussion-state")).toHaveTextContent("Discussion ended: you were away");
    expect(startButton()).not.toBeNull(); // offered, never pressed
    expect(composer()).toHaveValue("@alpha one more thing");
  });

  it("only two modules can send either request, and each from a person's action (a reviewer's tripwire)", () => {
    const root = join(__dirname, "..");
    const files = (dir: string): string[] => readdirSync(dir).flatMap((n) => (statSync(join(dir, n)).isDirectory() ? files(join(dir, n)) : /\.tsx?$/.test(n) && !/\.test\./.test(n) ? [join(dir, n)] : []));
    const callers = files(root).filter((f) => /ownerActions\.(discuss|send)\b/.test(readFileSync(f, "utf8"))).map((f) => f.replaceAll("\\", "/").split("/src/")[1]);
    expect(callers.sort()).toEqual(["rooms/Composer.tsx", "rooms/Discussion.tsx"]);
  });
});
