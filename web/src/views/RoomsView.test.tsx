// Chatrooms (UI spec 7): CR-1 to CR-11, the owner controls, hostile text and a
// long transcript. The server here is tests/fakeRooms.ts, so every flow that the
// real server does not serve yet runs against that fake only.
import { act, fireEvent, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { FakeRooms, exampleRooms } from "../../tests/fakeRooms";
import { FIXTURE_MARKER, NOW } from "../../tests/fixtures";
import { FakeEventSource } from "../../tests/network";
import { renderApp } from "../../tests/render";
import { resetComposerMemory } from "../rooms/Composer";
import { ROOMS_META, ROOMS_READ_ONLY_META, roomsNet } from "../../tests/roomsHarness";

const REL = `${FIXTURE_MARKER}-release-review`;
const DOCS = `${FIXTURE_MARKER}-docs-sweep`;

beforeEach(() => {
  FakeEventSource.reset();
  vi.useFakeTimers({ toFake: ["Date"] });
  vi.setSystemTime(NOW);
});
afterEach(() => {
  resetComposerMemory();
  vi.unstubAllGlobals();
  vi.useRealTimers();
  window.localStorage.clear();
});

const live = () => screen.getByTestId("live-region");
const setup = (fake = exampleRooms(), meta = ROOMS_META) => ({ fake, net: roomsNet(fake, meta) });
const user = () => userEvent.setup({ advanceTimers: vi.advanceTimersByTime });
const transcript = () => screen.getByRole("region", { name: "Transcript" });
const openRoom = async (id = REL, search = "") => {
  const view = renderApp(`/rooms/${id}${search}`);
  await screen.findByRole("heading", { level: 1 });
  await screen.findByRole("list", { name: "Messages, oldest first" });
  return view;
};
const ownerCalls = (net: ReturnType<typeof roomsNet>, action: string) => net.calls.filter((c) => c.method === "POST" && c.url === `/v1/rooms/owner/${action}`);
const bodyOf = (c: { body: string | undefined }) => JSON.parse(c.body ?? "{}") as Record<string, unknown>;
const type = (el: HTMLElement, value: string) => fireEvent.change(el, { target: { value } });
const composer = () => screen.getByRole("combobox", { name: "Message to the room" });
const wake = (room?: string) => act(() => FakeEventSource.last!.emit("rooms", JSON.stringify(room ? { id: room } : {})));
const seatRow = (h: string) => document.querySelector(`[data-seat="${h}"]`) as HTMLElement;

describe("the room list (CR-2)", () => {
  it("sorts waiting rooms first with the whole reason, and shows no number that could be read as unread", async () => {
    setup();
    renderApp("/rooms");
    expect(await screen.findByRole("heading", { level: 1, name: "Rooms" })).toBeInTheDocument();
    const nav = await screen.findByRole("navigation", { name: "Rooms" });
    const links = within(nav).getAllByRole("link");
    expect(links.map((l) => l.querySelector(".room-row__name")?.textContent)).toEqual(["Release review", "Docs sweep", "Planning", "On hold"]);
    expect(links[0]).toHaveTextContent("Waiting on you");
    expect(links[0]).toHaveTextContent("@beta asked you (#5)"); // the server's own words, in full
    expect(links[1]).toHaveTextContent("Working");
    expect(links[2]).toHaveTextContent("Quiet");
    expect(links[3]).toHaveTextContent("Paused");
    expect(within(nav).getAllByRole("heading", { level: 3 }).map((h) => h.textContent)).toEqual(["Waiting on you", "Working", "Quiet", "Paused"]);
    // D-m: a room says how many seats it has in words; nothing in a row or in the app nav is a bare number.
    for (const el of nav.querySelectorAll("*")) if (el.children.length === 0) expect((el.textContent ?? "").trim()).not.toMatch(/^\d+$/);
    expect(links[0]).toHaveTextContent("5 seats");
    expect(screen.getByRole("navigation", { name: "Primary" })).toHaveTextContent(/Rooms/);
    expect(screen.getByRole("navigation", { name: "Primary" }).textContent).not.toMatch(/\d/);
  });

  it("closed rooms load only when asked for", async () => {
    const { net } = setup();
    renderApp("/rooms");
    await screen.findByRole("navigation", { name: "Rooms" });
    expect(net.calls.some((c) => c.url.includes("status=closed"))).toBe(false);
    await user().click(screen.getByText("Closed rooms"));
    expect(await screen.findByRole("link", { name: /Old sprint/ })).toHaveTextContent("Closed");
  });

  it("an empty server says what a room is and shows the command", async () => {
    setup(new FakeRooms());
    renderApp("/rooms");
    expect(await screen.findByText("No rooms yet")).toBeInTheDocument();
    expect(screen.getByText("opskit room owner create --name <name>")).toBeInTheDocument();
  });

  it("an unknown room state is said, never guessed", async () => {
    const fake = exampleRooms();
    const orig = fake.summary.bind(fake);
    fake.summary = (r) => ({ ...orig(r), state: "sleeping" });
    setup(fake);
    renderApp("/rooms");
    await screen.findByRole("navigation", { name: "Rooms" });
    expect(screen.getAllByText("Unrecognized state: sleeping").length).toBeGreaterThan(0);
  });
});

describe("opening a room (CR-1)", () => {
  it("only ever reads: GETs, never the seat read, and nothing in the fake's log is an action", async () => {
    const { fake, net } = setup();
    await openRoom();
    await screen.findByText("Please review the release notes.", { exact: false });
    // A wake refetch too: still reads.
    wake(REL);
    await waitFor(() => expect(net.calls.filter((c) => c.url.includes("since_seq")).length).toBeGreaterThan(0));
    expect(net.calls.length).toBeGreaterThan(3);
    expect(net.calls.every((c) => c.method === "GET")).toBe(true);
    expect(net.calls.some((c) => c.url.includes("/v1/rooms/read"))).toBe(false);
    expect(fake.log.some((l) => l.startsWith("ACTION") || l.startsWith("POST"))).toBe(false);
    const paths = new Set(net.calls.map((c) => c.url.split("?")[0]));
    for (const p of paths) expect(["/v1/meta", "/v1/fleet/nodes", "/v1/fleet-events/stream", "/v1/rooms", "/v1/rooms/requests", `/v1/rooms/${REL}`, `/v1/rooms/${REL}/messages`]).toContain(p);
  });

  it("shows the transcript with grouped headers, author and model text, dividers and the references", async () => {
    setup();
    await openRoom();
    const t = transcript();
    const msg2 = t.querySelector("#seq-2")!;
    const msg3 = t.querySelector("#seq-3")!;
    expect(msg2).toHaveTextContent("alpha");
    expect(msg2).toHaveTextContent("model-x"); // identity without colour: handle and model as text
    expect(msg2.classList.contains("msg--head")).toBe(true);
    expect(msg3.classList.contains("msg--head")).toBe(false); // the same seat within 3 minutes shares a header
    expect(t.querySelector("#seq-1")).toHaveTextContent("You");
    expect(within(t).getAllByText(/later —$/).length).toBeGreaterThan(0); // a long silence is said
    const ask = t.querySelector("#seq-5") as HTMLElement;
    expect(ask).toHaveTextContent("to you");
    expect(within(ask).getByRole("link", { name: "#4" })).toHaveAttribute("href", "#seq-4");
    expect(within(ask).getByText("@owner").closest(".mention")).toHaveTextContent("(you)");
    expect(within(t).getByRole("region", { name: "Code" })).toHaveTextContent("go test ./...");
  });
});

describe("what an agent or an owner label can and cannot say about itself", () => {
  const BIDI = /[\u202A-\u202E\u2066-\u2069]/;
  it("a turn's failure reason and a room name in the close dialog carry no bidirectional characters", async () => {
    const fake = new FakeRooms().seat({ handle: "alpha", model: "model-x" });
    fake.room("rr", "Release \u202Eweiver\u202C", ["alpha"]);
    fake.say("rr", "owner", "hello @alpha");
    fake.turn("rr", "alpha", "failed", { reason: "ok \u202Etxt.exe\u202C done" });
    setup(fake);
    await openRoom("rr");
    expect(transcript().querySelector("[data-turn-id]")!.textContent).not.toMatch(BIDI);
    expect(transcript().querySelector("[data-turn-id]")).toHaveTextContent("ok txt.exe done");
    await user().click(screen.getByRole("button", { name: "Close room…" }));
    const dlg = screen.getByRole("dialog");
    expect(dlg.textContent).not.toMatch(BIDI);
    expect(within(dlg).getByRole("heading")).toHaveTextContent("Close Release weiver?");
  });

  it("the owner is 'You (owner)', so a seat called you does not read as the owner", async () => {
    const fake = new FakeRooms().seat({ handle: "you" }).seat({ handle: "alpha" });
    fake.room("rr", "Room", ["you", "alpha"]);
    fake.say("rr", "owner", "from the owner");
    fake.say("rr", "you", "from a seat that is called you");
    setup(fake);
    await openRoom("rr");
    expect(transcript().querySelector("#seq-1 .msg__author")).toHaveTextContent("You (owner)");
    expect(transcript().querySelector("#seq-2 .msg__author")).toHaveTextContent(/^you/);
    expect(transcript().querySelector("#seq-2 .msg__author")).not.toHaveTextContent("(owner)");
  });
});

describe("an owner action leaves the page honest", () => {
  const focusNotLost = async () => waitFor(() => expect(document.activeElement).not.toBe(document.body));

  it("a message sent while the owner switches rooms is not left in the composer as unsent", async () => {
    const { fake, net } = setup();
    await openRoom();
    const u = user();
    let release = () => {};
    const gate = new Promise<void>((r) => (release = r));
    const orig = fake.handle.bind(fake);
    fake.handle = async (m, url, body) => {
      if (m === "POST" && url.includes("/owner/send")) await gate;
      return orig(m, url, body);
    };
    type(composer(), "ship it");
    await u.click(screen.getByRole("button", { name: "Send" }));
    await u.click(screen.getAllByRole("link", { name: /Docs sweep/ })[0]!); // another room while the send is in flight
    await screen.findByRole("heading", { level: 1, name: "Docs sweep" });
    release();
    await waitFor(() => expect(fake.rooms.get(REL)!.messages.some((m) => m.body === "ship it")).toBe(true));
    await u.click(screen.getAllByRole("link", { name: /Release review/ })[0]!);
    await screen.findByRole("heading", { level: 1, name: "Release review" });
    await waitFor(() => expect(screen.getAllByText("ship it").length).toBeGreaterThan(0)); // it is in the transcript
    expect(composer()).toHaveValue(""); // and not still waiting to be sent
    expect(ownerCalls(net, "send")).toHaveLength(1);
  });

  it("closing the room, removing a seat, applying seat turns and approving a request each leave focus on something real", async () => {
    setup();
    await openRoom();
    const u = user();
    await u.click(within(seatRow("beta")).getByRole("button", { name: /Manage/ }));
    const rm = screen.getByRole("button", { name: "Remove from this room" });
    await u.click(rm);
    await u.click(rm);
    await waitFor(() => expect(seatRow("beta")).toBeNull());
    await focusNotLost();
    expect(document.activeElement).toBe(document.querySelector("[data-region=\"seats\"] h2[data-owner-home]")); // the seats' heading

    await u.click(screen.getByRole("button", { name: /Seat turns .* left/ }));
    type(screen.getByRole("spinbutton", { name: "Seat turns" }), "3");
    await u.click(screen.getByRole("button", { name: "Apply" }));
    await waitFor(() => expect(screen.queryByRole("button", { name: "Apply" })).toBeNull());
    await focusNotLost();

    await u.click(within(screen.getByRole("region", { name: /Requests to you/ })).getByRole("button", { name: "Approve" }));
    await waitFor(() => expect(screen.queryByRole("button", { name: "Approve" })).toBeNull());
    await focusNotLost();

    await u.click(screen.getByRole("button", { name: "Close room…" }));
    await u.click(within(screen.getByRole("dialog")).getByRole("button", { name: "Close room" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    await screen.findByText(/This room is closed\./);
    await focusNotLost();
  });

  it("Try again leaves focus on the room's heading, not on the body", async () => {
    setup();
    await openRoom();
    await user().click(screen.getByRole("button", { name: "Try again" }));
    await waitFor(() => expect(transcript().querySelectorAll("[data-turn-id]")).toHaveLength(2));
    await waitFor(() => expect(document.activeElement).toBe(screen.getByRole("heading", { level: 1 })));
  });

  it("the budget popover shows the budget as it is now each time it opens", async () => {
    const { fake } = setup();
    await openRoom();
    const u = user();
    await u.click(screen.getByRole("button", { name: /Seat turns 6 of 6 left/ }));
    expect(screen.getByRole("spinbutton", { name: "Seat turns" })).toHaveValue(6);
    await u.click(screen.getByRole("button", { name: "Cancel" }));
    fake.rooms.get(REL)!.budget = 4; // changed by someone else
    wake(REL);
    await screen.findByRole("button", { name: /Seat turns 4 of 4 left/ });
    await u.click(screen.getByRole("button", { name: /Seat turns 4 of 4 left/ }));
    expect(screen.getByRole("spinbutton", { name: "Seat turns" })).toHaveValue(4);
  });

  it("a failed Load earlier is a read error with a Retry, not a refused owner action", async () => {
    const fake = new FakeRooms().seat({ handle: "alpha" });
    fake.room("big", "Big", ["alpha"]);
    fake.bulk("big", 120);
    const orig = fake.handle.bind(fake);
    fake.handle = async (m, url, body) => (url.includes("before_seq") ? { status: 500, json: { error: "boom", hint: "" } } : orig(m, url, body));
    setup(fake);
    await openRoom("big");
    await user().click(screen.getByRole("button", { name: "Load earlier messages" }));
    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("Could not load earlier messages");
    expect(alert.textContent).not.toContain("Nothing was changed");
    expect(within(alert).getByRole("button", { name: /Retry|Try again/ })).toBeInTheDocument();
  });
});

describe("the New room command carries what the dialog sends", () => {
  it("every field of the form is a flag, quoted when safe in both shells, a placeholder otherwise", async () => {
    setup();
    renderApp("/rooms");
    const u = user();
    await u.click(await screen.findByRole("button", { name: "New room…" }));
    const dlg = screen.getByRole("dialog", { name: "New room" });
    const copy = () => within(dlg).getByRole("button", { name: /^Copy as command/ }).getAttribute("aria-label");
    expect(copy()).toBe("Copy as command: opskit room owner create --name <name> --budget 6");
    type(within(dlg).getByRole("textbox", { name: "Name" }), "Docs sweep");
    type(within(dlg).getByRole("textbox", { name: "Purpose (optional)" }), "Fix the links.");
    await u.click(within(dlg).getByRole("checkbox", { name: "@alpha" }));
    await u.click(within(dlg).getByRole("checkbox", { name: "@beta" }));
    type(within(dlg).getByRole("spinbutton", { name: "Seat turns" }), "4");
    await u.click(within(dlg).getByRole("checkbox", { name: /listed/ }));
    expect(copy()).toBe("Copy as command: opskit room owner create --name 'Docs sweep' --purpose 'Fix the links.' --member alpha --member beta --budget 4 --listed");
    type(within(dlg).getByRole("textbox", { name: "Name" }), "Dan's room");
    expect(copy()).toContain("--name <name> --purpose");
  });
});

describe("a proposed room", () => {
  const proposal = (extra: object) => ({ id: `${FIXTURE_MARKER}-req-9`, status: "pending", kind: "create", seat: "gamma", name: "Cleanup crew", created_at: new Date(NOW - 60_000).toISOString(), ...extra });

  it("shows the purpose and the proposed seats when the server sends them, and confirms who will be put in the room", async () => {
    const fake = exampleRooms();
    fake.requests.length = 0;
    fake.requests.push(proposal({ purpose: "Tidy the docs build.", members: ["alpha", "beta"] }));
    const { net } = setup(fake);
    renderApp("/rooms");
    const row = await screen.findByText(/@gamma proposes a new room: Cleanup crew/);
    const li = row.closest("li") as HTMLElement;
    expect(li).toHaveTextContent("Purpose: Tidy the docs build.");
    expect(li).toHaveTextContent("Proposes: @alpha, @beta");
    const u = user();
    await u.click(within(li).getByRole("button", { name: "Approve…" }));
    expect(ownerCalls(net, "confirm_request")).toHaveLength(0); // one click does not approve a room
    const dlg = screen.getByRole("dialog", { name: "Approve this new room?" });
    expect(dlg).toHaveTextContent("@gamma (the seat that asked)");
    expect(dlg).toHaveTextContent("@alpha");
    expect(dlg).toHaveTextContent("@beta");
    await u.click(within(dlg).getByRole("button", { name: "Approve and create the room" }));
    await waitFor(() => expect(ownerCalls(net, "confirm_request")).toHaveLength(1));
    expect(fake.rooms.get("cleanup-crew")!.members).toEqual(["alpha", "beta", "gamma"]) // the server lists them by the handle when they joined together;
  });

  it("says plainly when the server did not report the purpose or the seats", async () => {
    const fake = exampleRooms();
    fake.requests.length = 0;
    fake.requests.push(proposal({}));
    setup(fake);
    renderApp("/rooms");
    const li = (await screen.findByText(/@gamma proposes a new room/)).closest("li") as HTMLElement;
    expect(li).toHaveTextContent("The server did not report its purpose.");
    expect(li).toHaveTextContent("The server did not report which seats it proposes.");
    await user().click(within(li).getByRole("button", { name: "Approve…" }));
    expect(screen.getByRole("dialog")).toHaveTextContent("The server did not report which other seats it proposed");
  });

  it("does not call the seats unreported when the request proposes invites instead", async () => {
    const fake = exampleRooms();
    fake.requests.length = 0;
    fake.requests.push(proposal({ purpose: "Write the guide.", invites: [{ seat: "helper", machine_id: "machine-one" }] }));
    setup(fake);
    renderApp("/rooms");
    const li = (await screen.findByText(/@gamma proposes a new room/)).closest("li") as HTMLElement;
    await user().click(within(li).getByRole("button", { name: "Approve…" }));
    const dlg = screen.getByRole("dialog");
    expect(dlg).toHaveTextContent("@helper");
    expect(dlg).not.toHaveTextContent("The server did not report which other seats it proposed");
  });

  it("a join request is still one click: it adds the seat and nothing else", async () => {
    const { net } = setup();
    renderApp("/rooms");
    await user().click(await screen.findByRole("button", { name: "Approve" }));
    await waitFor(() => expect(ownerCalls(net, "confirm_request")).toHaveLength(1));
  });
});

describe("a jump to an old message (#n)", () => {
  const link = (n: number) => within(transcript()).getAllByRole("link", { name: `#${n}` }).find((a) => a.className.includes("ref") && a.closest("article")?.id !== `seq-${n}`) as HTMLElement;
  const earlierCalls = (net: ReturnType<typeof roomsNet>, room: string) => net.calls.filter((c) => c.url.startsWith(`/v1/rooms/${room}/messages`) && c.url.includes("before_seq"));

  it("loads a few older pages at most, then says the message is not loaded", async () => {
    const fake = exampleRooms();
    fake.bulk(DOCS, 3000, (i) => (i === 3000 ? "this is about #1" : `message ${i}`));
    const { net } = setup(fake);
    await openRoom(DOCS);
    await user().click(link(1));
    await waitFor(() => expect(screen.getByText(/#1 is older than what is loaded/)).toBeInTheDocument());
    expect(earlierCalls(net, DOCS).length).toBe(5); // 5 pages of 200, not 15
    expect(live()).toHaveTextContent("#1 is not loaded");
  });

  it("stops when the room is left", async () => {
    const fake = exampleRooms();
    fake.bulk(DOCS, 3000, (i) => (i === 3000 ? "this is about #1" : `message ${i}`));
    const { net } = setup(fake);
    await openRoom(DOCS);
    const u = user();
    let release!: () => void;
    fake.gate = new Promise<void>((r) => (release = r));
    await u.click(link(1)); // the first older page is asked for and held
    await waitFor(() => expect(earlierCalls(net, DOCS)).toHaveLength(1));
    await u.click(screen.getByRole("link", { name: /Planning/ })); // another room
    release();
    fake.gate = null;
    await screen.findByRole("heading", { level: 1, name: "Planning" });
    await new Promise((r) => setTimeout(r, 50));
    expect(earlierCalls(net, DOCS).length).toBeLessThanOrEqual(1);
  });
});

describe("the roster (CR-7)", () => {
  it("sorts seats working, waking, unreachable, idle, empty, muted and shows state as glyph and word", async () => {
    setup();
    await openRoom(REL);
    const seats = within(screen.getByRole("list", { name: "Seats" })).getAllByRole("listitem");
    expect(seats.map((s) => s.getAttribute("data-seat"))).toEqual(["gamma", "alpha", "beta", "delta", "epsilon"]);
    expect(seats[0]).toHaveTextContent("Unreachable");
    expect(seats[1]).toHaveTextContent("Idle");
    expect(seats[1]).toHaveTextContent("Doing: Rewriting the loader");
    expect(seats[3]).toHaveTextContent("No session");
    expect(seats[4]).toHaveTextContent("Muted");
    expect(seats[1]).toHaveTextContent("model-x");
    expect(seats[1]).toHaveTextContent("example-app");
    expect(seats[1]).toHaveTextContent("workstation-a");
    for (const chip of document.querySelectorAll(".seat .chip")) {
      expect(chip.querySelector("svg.glyph")).not.toBeNull(); // X-10: a glyph and a word, never colour alone
      expect((chip.textContent ?? "").trim().length).toBeGreaterThan(0);
    }
  });

  it("puts working first, and a waking seat says why it waits", async () => {
    const fake = exampleRooms();
    fake.seat({ handle: "beta", model: "model-y", runtime: "runtime-two", repo: "example-lib", machine_id: "workstation-b", wake_kind: "poll", state_detail: "not checking" });
    fake.turn(DOCS, "beta", "queued");
    setup(fake);
    await openRoom(DOCS);
    const seats = within(screen.getByRole("list", { name: "Seats" })).getAllByRole("listitem");
    expect(seats.map((s) => s.getAttribute("data-seat-state"))).toEqual(["working", "waking"]);
    expect(seats[1]).toHaveTextContent("Not checking: this seat has not looked for turns for 45 seconds.");
    expect(transcript()).toHaveTextContent("Waiting for @beta to check in"); // a poll seat's queued turn
  });

  it("never shows a state the server did not send: seats say 'State not reported', rooms too", async () => {
    const fake = exampleRooms();
    fake.omitState = true;
    setup(fake);
    await openRoom(REL);
    const seats = Array.from(document.querySelectorAll<HTMLElement>(".seat"));
    expect(seats).toHaveLength(5);
    for (const s of seats) {
      expect(s).toHaveTextContent("State not reported");
      expect(s.textContent).not.toMatch(/\b(Idle|Working|Waking|Muted|Unreachable|No session)\b/);
    }
    expect(screen.getByText("This server did not say what the seats are doing, so no state is shown.")).toBeInTheDocument();
    expect(screen.getAllByText("State not reported").length).toBeGreaterThan(5); // the room's own state as well
  });
});

describe("prompts (CR-3, D-a to D-d)", () => {
  it("renders an open ask and a failed turn inline, with the navigator naming them", async () => {
    setup();
    await openRoom();
    const ask = transcript().querySelector('[data-prompt-seq="5"]') as HTMLElement;
    expect(ask).toHaveTextContent("Request to you from @beta");
    expect(within(ask).getByRole("button", { name: "Reply" })).toBeInTheDocument();
    expect(within(ask).getByRole("button", { name: "Dismiss" })).toBeInTheDocument();
    const turn = transcript().querySelector('[data-turn-id="1"]') as HTMLElement;
    expect(turn).toHaveTextContent("@gamma could not be reached: the session did not answer");
    expect(within(turn).getByRole("button", { name: "Try again" })).toBeEnabled();
    expect(screen.getByTestId("prompts-words")).toHaveTextContent("2 prompts waiting for your review");
  });

  it("a failed turn's copy icons each sit directly after their own button, and say which command they copy", async () => {
    setup();
    await openRoom();
    const turn = transcript().querySelector('[data-turn-id="1"]') as HTMLElement;
    const own = (name: string) => {
      const button = within(turn).getByRole("button", { name });
      // The icon is the next control after the button, not after the pair.
      const icon = button.nextElementSibling as HTMLElement | null;
      expect(icon, `${name} has its copy icon right after it`).not.toBeNull();
      return icon!.getAttribute("aria-label") ?? "";
    };
    const retry = own("Try again");
    const dismiss = own("Dismiss");
    expect(retry).toMatch(/^Copy as command: /);
    expect(dismiss).toMatch(/^Copy as command: /);
    expect(retry).not.toBe(dismiss);
  });

  it("the navigator steps through the prompts, announces 'Prompt 2 of 2: …' and moves focus to the first action", async () => {
    setup();
    await openRoom();
    const u = user();
    await u.click(screen.getByRole("button", { name: "Next prompt" }));
    await waitFor(() => expect(live()).toHaveTextContent("Prompt 1 of 2: @beta asks"));
    await waitFor(() => expect(within(transcript().querySelector('[data-prompt-seq="5"]') as HTMLElement).getByRole("button", { name: "Reply" })).toHaveFocus());
    await u.click(screen.getByRole("button", { name: "Next prompt" }));
    await waitFor(() => expect(live()).toHaveTextContent("Prompt 2 of 2: @gamma could not be reached"));
    await waitFor(() => expect(screen.getByRole("button", { name: "Try again" })).toHaveFocus());
    await u.click(screen.getByRole("button", { name: "Previous prompt" }));
    await waitFor(() => expect(live()).toHaveTextContent("Prompt 1 of 2: @beta asks"));
  });

  it("Reply puts @asker in the composer; an unrelated owner message leaves the prompt open, a message to the asker answers it (CR-3)", async () => {
    const { net } = setup();
    await openRoom();
    const u = user();
    await u.click(within(transcript().querySelector('[data-prompt-seq="5"]') as HTMLElement).getByRole("button", { name: "Reply" }));
    expect(composer()).toHaveValue("@beta ");
    expect(composer()).toHaveFocus();
    // An unrelated owner message (no mention of the asker) answers nothing.
    type(composer(), "Thanks everyone, carry on.");
    await u.click(screen.getByRole("button", { name: "Send" }));
    await waitFor(() => expect(ownerCalls(net, "send")).toHaveLength(1));
    await waitFor(() => expect(transcript()).toHaveTextContent("Thanks everyone, carry on."));
    expect(transcript().querySelector('[data-prompt-seq="5"]')).not.toBeNull();
    expect(screen.getByTestId("prompts-words")).toHaveTextContent("2 prompts waiting for your review");
    // A message that mentions the asker answers it.
    type(composer(), "@beta yes, mention the removed flag.");
    await u.click(screen.getByRole("button", { name: "Send" }));
    await waitFor(() => expect(transcript().querySelector('[data-prompt-seq="5"]')).toBeNull());
    // The room no longer lists the ask, so the page says only that it is resolved: it does not re-read the message to say how.
    expect(transcript().querySelector("#seq-5")).toHaveTextContent("Resolved");
    expect(screen.getByTestId("prompts-words")).toHaveTextContent("1 prompt waiting for your review");
  });

  it("Dismiss clears the prompt; the ask reads 'Resolved' until the message is loaded again, and then says how it ended (D-d)", async () => {
    const { net } = setup();
    const view = await openRoom();
    await user().click(within(transcript().querySelector('[data-prompt-seq="5"]') as HTMLElement).getByRole("button", { name: "Dismiss" }));
    await waitFor(() => expect(transcript().querySelector('[data-prompt-seq="5"]')).toBeNull());
    expect(transcript().querySelector("#seq-5")).toHaveTextContent("Resolved");
    expect(bodyOf(ownerCalls(net, "dismiss")[0]!)).toEqual({ room: REL, seq: 5 });
    view.unmount();
    await openRoom(); // a new visit loads the message afresh
    expect(transcript().querySelector("#seq-5")).toHaveTextContent("Dismissed by owner");
  });

  it("Try again starts a turn for the seat, as the same row's successor", async () => {
    const { net } = setup();
    await openRoom();
    await user().click(screen.getByRole("button", { name: "Try again" }));
    await waitFor(() => expect(bodyOf(ownerCalls(net, "force_turn")[0]!)).toEqual({ room: REL, seat: "gamma" }));
    await waitFor(() => expect(transcript().querySelectorAll("[data-turn-id]")).toHaveLength(2));
    // The old failed line no longer waits on anyone, and says nothing the owner did not do: it was not dismissed.
    const old = transcript().querySelector('[data-turn-id="1"]') as HTMLElement;
    expect(old).not.toHaveTextContent(/Dismissed/);
    expect(old).not.toHaveTextContent(/Waiting on you/);
    expect(within(old).queryByRole("button")).toBeNull();
  });

  it("a spent budget is a banner with Set seat turns, and the header says how many are left", async () => {
    const fake = exampleRooms();
    fake.rooms.get(REL)!.budgetBlocked = "gamma";
    fake.rooms.get(REL)!.used = 6;
    setup(fake);
    await openRoom();
    expect(screen.getByText(/Write a message to start again, or raise the limit\./)).toBeInTheDocument();
    expect(document.querySelector(".room__reason")).toHaveTextContent("@beta asked you (#5) and 2 more"); // the server's words for the first prompt, once
    expect(screen.getByRole("button", { name: /Seat turns 0 of 6 left/ })).toBeInTheDocument();
    expect(screen.getByTestId("prompts-words")).toHaveTextContent("3 prompts waiting for your review");
  });
});

describe("the composer (CR-4)", () => {
  it("states its effect while typing, names each model, and says when no seat will take a turn", async () => {
    setup();
    await openRoom();
    const u = user();
    const effect = () => screen.getByTestId("composer-effect");
    expect(effect()).toHaveTextContent("No seat will take a turn.");
    await u.click(composer());
    await u.type(composer(), "hello");
    expect(effect()).toHaveTextContent("No seat will take a turn.");
    await u.type(composer(), " @alpha look");
    expect(effect()).toHaveTextContent("@alpha (model-x) takes a turn.");
    await u.type(composer(), " and @beta ");
    expect(effect()).toHaveTextContent("@alpha (model-x) and @beta (model-y) take a turn.");
    expect(effect()).toHaveTextContent("Seat turns: 6 of 6 left now; sending sets them back to 6.");
    await u.type(composer(), "@epsilon @delta @nobody ");
    expect(effect()).toHaveTextContent("@epsilon is muted; @delta has no session to wake; @nobody is not in this room.");
  });

  it("suggests the room's seats after @ and inserts the one picked; @owner is never offered", async () => {
    setup();
    await openRoom();
    const u = user();
    await u.click(composer());
    await u.type(composer(), "ask @");
    const box = await screen.findByRole("listbox", { name: "Seats in this room" });
    expect(within(box).getAllByRole("option").map((o) => o.textContent?.trim().split(" ")[0])).toEqual(["@alpha", "@beta", "@gamma", "@delta", "@epsilon"]);
    await u.type(composer(), "be");
    expect(within(screen.getByRole("listbox")).getAllByRole("option")).toHaveLength(1);
    await u.keyboard("{Enter}");
    expect(composer()).toHaveValue("ask @beta ");
    expect(screen.queryByRole("listbox")).toBeNull();
    await u.type(composer(), "@ow");
    expect(screen.queryByRole("listbox")).toBeNull(); // @owner is the agents' word for you
  });

  it("limits a message to 16 KiB by bytes: exactly at the limit is sent, one byte over is not", async () => {
    setup();
    await openRoom();
    type(composer(), "a".repeat(16384));
    expect(screen.getByRole("button", { name: "Send" })).toBeEnabled();
    type(composer(), "a".repeat(16385));
    expect(screen.getByRole("button", { name: "Send" })).toBeDisabled();
    expect(screen.getByText(/Too long: 16\.0 KiB of 16\.0 KiB\./)).toBeInTheDocument();
    // Characters are not bytes: 8,193 two-byte characters are 16,386 bytes.
    type(composer(), "é".repeat(8193));
    expect(screen.getByRole("button", { name: "Send" })).toBeDisabled();
    type(composer(), "é".repeat(8192));
    expect(screen.getByRole("button", { name: "Send" })).toBeEnabled();
  });

  it("keeps the draft through a refetch, retries a failed send with the same id, and a changed text gets a new one", async () => {
    const fake = exampleRooms();
    const { net } = setup(fake);
    await openRoom();
    const u = user();
    type(composer(), "first draft");
    wake(REL);
    await waitFor(() => expect(net.calls.filter((c) => c.url.includes("since_seq")).length).toBe(1));
    expect(composer()).toHaveValue("first draft"); // a wake never resets the composer
    fake.refuse.set("send", { status: 503, json: { error: "the server's database is busy", hint: "" }, headers: { "Retry-After": "2" } });
    await u.click(screen.getByRole("button", { name: "Send" }));
    expect(await screen.findByText("The server is busy. Nothing was changed.")).toBeInTheDocument();
    expect(composer()).toHaveValue("first draft");
    fake.refuse.delete("send");
    await u.click(within(screen.getByRole("form", { name: "Write to the room" })).getByRole("button", { name: "Try again" }));
    await waitFor(() => expect(composer()).toHaveValue(""));
    const ids = ownerCalls(net, "send").map((c) => bodyOf(c).id);
    expect(ids).toHaveLength(2);
    expect(ids[0]).toBe(ids[1]); // the retry carries the id of the first try
    type(composer(), "second");
    await u.click(screen.getByRole("button", { name: "Send" }));
    await waitFor(() => expect(ownerCalls(net, "send")).toHaveLength(3));
    expect(bodyOf(ownerCalls(net, "send")[2]!).id).not.toBe(ids[0]);
  });

  it("a server without room controls says so instead of offering a composer", async () => {
    setup(exampleRooms(), ROOMS_READ_ONLY_META);
    await openRoom();
    expect(screen.queryByRole("combobox", { name: "Message to the room" })).toBeNull();
    expect(screen.getByText("Writing to a room needs room controls, which this server does not offer.")).toBeInTheDocument();
  });
});

describe("owner controls (CR-5, CR-6)", () => {
  it("are offered only when the server advertises rooms.owner, and the absence is said", async () => {
    setup(exampleRooms(), ROOMS_READ_ONLY_META);
    await openRoom();
    expect(screen.getByTestId("rooms-readonly")).toHaveTextContent("This server does not offer room controls, so this view is read-only");
    for (const name of [/New room/, /Pause room/, /Close room/, /Manage/, /Add seat/, /^Reply$/, /^Dismiss$/, /Try again/, /^Send$/, /Approve/, /Copy as command/]) {
      expect(screen.queryByRole("button", { name })).toBeNull();
    }
    expect(screen.getByText(/Approving or declining needs room controls/)).toBeInTheDocument();
    expect(screen.getByText(/Seat turns 6 of 6 left/).closest("button")).toBeNull(); // plain text, not a control
  });

  it("with no rooms capability the view says Not offered and the nav has no Rooms", async () => {
    setup(exampleRooms(), { ...ROOMS_META, capabilities: ["fleet.nodes", "stream.typed"] });
    renderApp("/rooms");
    expect(await screen.findByText("Not offered by this server.")).toBeInTheDocument();
    expect(within(screen.getByRole("navigation", { name: "Primary" })).queryByText("Rooms")).toBeNull();
  });

  /** Runs one control while GETs are held: it says Pending… until the refetch has answered (H6), then settles. */
  async function pendingThenDone(fake: FakeRooms, start: () => Promise<void>) {
    let release!: () => void;
    fake.gate = new Promise<void>((r) => (release = r));
    await start();
    await waitFor(() => expect(screen.getAllByRole("button", { name: /Pending…/ }).length).toBeGreaterThan(0));
    for (const b of screen.getAllByRole("button", { name: /Pending…/ })) expect(b).toBeDisabled();
    fake.gate = null;
    release();
    await waitFor(() => expect(screen.queryAllByRole("button", { name: /Pending…/ })).toHaveLength(0));
  }

  it("each action has its own route, is called once, and says Pending… until the refetch", async () => {
    const fake = exampleRooms();
    const { net } = setup(fake);
    await openRoom();
    const u = user();
    const manage = async (h: string) => u.click(within(seatRow(h)).getByRole("button", { name: /Manage/ }));

    // pause, then resume
    await pendingThenDone(fake, () => u.click(screen.getByRole("button", { name: "Pause room" })));
    expect(bodyOf(ownerCalls(net, "pause")[0]!)).toEqual({ room: REL, on: true });
    expect(await screen.findByText("Paused — no turns will start. Messages are still recorded.")).toBeInTheDocument();
    await u.click(screen.getByRole("button", { name: "Resume room" }));
    await waitFor(() => expect(screen.queryByText(/Paused — no turns/)).toBeNull());
    expect(bodyOf(ownerCalls(net, "pause")[1]!)).toEqual({ room: REL, on: false });

    // take a turn, mute, unmute
    await manage("beta");
    await u.click(within(seatRow("beta")).getByRole("button", { name: "Take a turn" }));
    await waitFor(() => expect(ownerCalls(net, "force_turn")).toHaveLength(1));
    expect(bodyOf(ownerCalls(net, "force_turn")[0]!)).toEqual({ room: REL, seat: "beta" });
    await manage("alpha");
    await u.click(within(seatRow("alpha")).getByRole("button", { name: "Mute" }));
    await waitFor(() => expect(within(seatRow("alpha")).getByRole("button", { name: "Unmute" })).toBeInTheDocument());
    expect(bodyOf(ownerCalls(net, "mute")[0]!)).toEqual({ room: REL, seat: "alpha", on: true });
    await u.click(within(seatRow("alpha")).getByRole("button", { name: "Unmute" }));
    await waitFor(() => expect(ownerCalls(net, "mute")).toHaveLength(2));

    // set the seat-turn budget
    await u.click(screen.getByRole("button", { name: /Seat turns 6 of 6 left/ }));
    const pop = screen.getByRole("group", { name: "Seat turns" });
    type(within(pop).getByLabelText("Seat turns"), "3");
    await u.click(within(pop).getByRole("button", { name: "Apply" }));
    await waitFor(() => expect(screen.getByRole("button", { name: /Seat turns 3 of 3 left/ })).toBeInTheDocument());
    expect(bodyOf(ownerCalls(net, "set_budget")[0]!)).toEqual({ room: REL, budget: 3 });

    // add a seat (the server refuses a handle no session has taken, so zeta has taken a seat)
    fake.seat({ handle: "zeta" });
    await u.click(screen.getByRole("button", { name: "Add seat…" }));
    const dlg = screen.getByRole("dialog");
    await u.type(within(dlg).getByLabelText("Seat handle"), "zeta");
    await u.click(within(dlg).getByRole("button", { name: "Add seat" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(bodyOf(ownerCalls(net, "add_member")[0]!)).toEqual({ room: REL, seat: "zeta" });

    // approve a request, decline another
    fake.requests.push({ id: `${FIXTURE_MARKER}-req-2`, status: "pending", kind: "create", seat: "gamma", name: "Cleanup crew", created_at: new Date(NOW - 60_000).toISOString() });
    wake();
    await screen.findByText(/@gamma proposes a new room: Cleanup crew/);
    const req = (n: number) => document.querySelector(`[data-request="${FIXTURE_MARKER}-req-${n}"]`) as HTMLElement;
    await u.click(within(req(1)).getByRole("button", { name: "Approve" }));
    await waitFor(() => expect(ownerCalls(net, "confirm_request")).toHaveLength(1));
    expect(bodyOf(ownerCalls(net, "confirm_request")[0]!)).toEqual({ request: `${FIXTURE_MARKER}-req-1` });
    await u.click(within(req(2)).getByRole("button", { name: "Decline…" }));
    const deny = screen.getByRole("dialog");
    await u.type(within(deny).getByLabelText(/Reason/), "not now");
    await u.click(within(deny).getByRole("button", { name: "Decline request" }));
    await waitFor(() => expect(ownerCalls(net, "deny_request")).toHaveLength(1));
    expect(bodyOf(ownerCalls(net, "deny_request")[0]!)).toEqual({ request: `${FIXTURE_MARKER}-req-2`, reason: "not now" });
    await waitFor(() => expect(screen.queryByText(/Cleanup crew/)).toBeNull());

    // remove (two steps), delete the seat (typed handle), close (dialog)
    await manage("epsilon");
    await u.click(within(seatRow("epsilon")).getByRole("button", { name: "Remove from this room" }));
    expect(ownerCalls(net, "remove_member")).toHaveLength(0); // the first press only arms it
    await u.click(within(seatRow("epsilon")).getByRole("button", { name: "Confirm remove" }));
    await waitFor(() => expect(ownerCalls(net, "remove_member")).toHaveLength(1));
    expect(bodyOf(ownerCalls(net, "remove_member")[0]!)).toEqual({ room: REL, seat: "epsilon" });
    await waitFor(() => expect(document.querySelector('[data-seat="epsilon"]')).toBeNull());

    await manage("delta");
    await u.click(within(seatRow("delta")).getByRole("button", { name: "Delete seat…" }));
    const del = screen.getByRole("dialog");
    expect(within(del).getByRole("button", { name: "Delete seat" })).toBeDisabled();
    await u.type(within(del).getByLabelText("Type delta to confirm"), "delta");
    await u.click(within(del).getByRole("button", { name: "Delete seat" }));
    await waitFor(() => expect(ownerCalls(net, "delete_seat")).toHaveLength(1));
    expect(bodyOf(ownerCalls(net, "delete_seat")[0]!)).toEqual({ seat: "delta" });

    await u.click(screen.getByRole("button", { name: "Close room…" }));
    await u.click(within(screen.getByRole("dialog")).getByRole("button", { name: "Close room" }));
    await waitFor(() => expect(ownerCalls(net, "close")).toHaveLength(1));
    expect(bodyOf(ownerCalls(net, "close")[0]!)).toEqual({ room: REL });
    expect(await screen.findByText(/This room is closed\./)).toBeInTheDocument();
    expect(screen.queryByRole("combobox", { name: "Message to the room" })).toBeNull(); // the composer is replaced

    expect(ownerCalls(net, "pause")).toHaveLength(2);
    for (const a of ["force_turn", "remove_member", "delete_seat", "set_budget", "add_member", "confirm_request", "deny_request", "close"]) expect(ownerCalls(net, a)).toHaveLength(1);
  });

  it("send and create: Pending… until the refetch, and the new room opens", async () => {
    const fake = exampleRooms();
    const { net } = setup(fake);
    await openRoom();
    const u = user();
    type(composer(), "Status please, @alpha.");
    await pendingThenDone(fake, () => u.click(screen.getByRole("button", { name: "Send" })));
    expect(ownerCalls(net, "send")).toHaveLength(1);
    expect(bodyOf(ownerCalls(net, "send")[0]!)).toMatchObject({ room: REL, text: "Status please, @alpha." });
    expect(typeof bodyOf(ownerCalls(net, "send")[0]!).id).toBe("string");
    expect(await screen.findByText("Status please,", { exact: false })).toBeInTheDocument();
    await waitFor(() => expect(live()).toHaveTextContent("Message sent."));

    await u.click(screen.getByRole("button", { name: "New room…" }));
    const dlg = screen.getByRole("dialog", { name: "New room" });
    await u.click(within(dlg).getByRole("button", { name: "Create room" }));
    expect(within(dlg).getByText("A room needs a name.")).toBeInTheDocument();
    expect(ownerCalls(net, "create")).toHaveLength(0);
    await u.type(within(dlg).getByLabelText("Name"), "Cleanup crew");
    await u.click(within(dlg).getByLabelText("@alpha"));
    await u.type(within(dlg).getByLabelText(/Other seats/), "zeta");
    await u.click(within(dlg).getByRole("button", { name: "Create room" }));
    await waitFor(() => expect(ownerCalls(net, "create")).toHaveLength(1));
    expect(bodyOf(ownerCalls(net, "create")[0]!)).toEqual({ name: "Cleanup crew", members: ["alpha", "zeta"], budget: 6 });
    expect(await screen.findByRole("heading", { level: 1, name: "Cleanup crew" })).toBeInTheDocument();
    expect(window.location.pathname).toBe("/rooms/cleanup-crew"); // the server makes the id from the name
  });

  it("every control offers its action as a command that is exactly the text it copies", async () => {
    setup();
    await openRoom();
    const buttons = screen.getAllByRole("button", { name: /^Copy as command: / });
    expect(buttons.length).toBeGreaterThan(3);
    for (const b of buttons) {
      const cmd = b.getAttribute("aria-label")!.replace("Copy as command: ", "");
      expect(cmd).toMatch(/^opskit room owner [a-z-]+/);
      expect(b).toHaveAttribute("title", `Copy as command: ${cmd}`);
      // The TerminalCommand rule: nothing but command-safe values, or a <placeholder>.
      expect(cmd.replace(/<[a-z0-9-]+>/g, "")).toMatch(/^[A-Za-z0-9 ._:/-]+$/);
    }
    expect(screen.getByRole("button", { name: `Copy as command: opskit room owner pause --room ${REL}` })).toBeInTheDocument();
  });

  it("a refusal names what happened, changes nothing, and a 409 refetches", async () => {
    const fake = exampleRooms();
    const { net } = setup(fake);
    await openRoom();
    const u = user();
    fake.refuse.set("pause", { status: 409, json: { error: "the room changed", hint: "" } });
    const before = net.calls.filter((c) => c.url === `/v1/rooms/${REL}`).length;
    await u.click(screen.getByRole("button", { name: "Pause room" }));
    expect(await screen.findByText("This room changed. Review and try again.")).toBeInTheDocument();
    await waitFor(() => expect(net.calls.filter((c) => c.url === `/v1/rooms/${REL}`).length).toBeGreaterThan(before));
    expect(screen.getByRole("button", { name: "Pause room" })).toBeEnabled();
    fake.refuse.set("pause", { status: 403, json: { error: "forbidden", hint: "" } });
    await u.click(screen.getByRole("button", { name: "Pause room" }));
    expect(await screen.findByText("Your session cannot change rooms.")).toBeInTheDocument();
  });
});

describe("confirmations (CR-6)", () => {
  it("Close asks first, says what stays, Esc cancels and focus returns to the control", async () => {
    const { net } = setup();
    await openRoom();
    const u = user();
    const opener = screen.getByRole("button", { name: "Close room…" });
    await u.click(opener);
    const dlg = screen.getByRole("dialog");
    expect(dlg).toHaveTextContent("Close Release review?");
    expect(dlg).toHaveTextContent("The transcript and the latest briefing stay readable.");
    expect(dlg).toHaveTextContent("This cannot be undone.");
    await u.keyboard("{Escape}");
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(opener).toHaveFocus();
    expect(ownerCalls(net, "close")).toHaveLength(0);
  });

  it("Delete seat needs the handle typed, Esc cancels, focus returns", async () => {
    const { net } = setup();
    await openRoom();
    const u = user();
    await u.click(within(seatRow("beta")).getByRole("button", { name: /Manage/ }));
    const opener = screen.getByRole("button", { name: "Delete seat…" });
    await u.click(opener);
    expect(screen.getByRole("dialog")).toHaveTextContent("Delete seat @beta?");
    await u.type(screen.getByLabelText("Type beta to confirm"), "wrong");
    expect(screen.getByRole("button", { name: "Delete seat" })).toBeDisabled();
    await u.keyboard("{Escape}");
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(opener).toHaveFocus();
    expect(ownerCalls(net, "delete_seat")).toHaveLength(0);
  });

  it("Delete seat and Take a turn are disabled while the seat works, with the reason", async () => {
    setup();
    await openRoom(DOCS);
    await user().click(within(seatRow("alpha")).getByRole("button", { name: /Manage/ }));
    expect(screen.getByRole("button", { name: "Delete seat…" })).toBeDisabled();
    expect(screen.getByText("Not while it has a turn running.")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Take a turn" })).toBeDisabled();
    expect(screen.getByText("Not now: Already working.")).toBeInTheDocument();
  });

  it("Remove arms for a second press and Esc disarms it", async () => {
    const { net } = setup();
    await openRoom();
    const u = user();
    await u.click(within(seatRow("beta")).getByRole("button", { name: /Manage/ }));
    const rm = screen.getByRole("button", { name: "Remove from this room" });
    await u.click(rm);
    expect(rm).toHaveTextContent("Confirm remove");
    await waitFor(() => expect(live()).toHaveTextContent("press Confirm remove within 5 seconds"));
    await u.keyboard("{Escape}");
    expect(rm).toHaveTextContent("Remove from this room");
    expect(ownerCalls(net, "remove_member")).toHaveLength(0);
  });
});

describe("live updates (CR-9, CR-10)", () => {
  it("a rooms wake refetches the list, the room and what came after the last message; a room not on screen only goes stale", async () => {
    const { fake, net } = setup();
    await openRoom();
    const count = (p: string) => net.calls.filter((c) => c.url.split("?")[0] === p).length;
    const [list, detail, msgs] = [count("/v1/rooms"), count(`/v1/rooms/${REL}`), count(`/v1/rooms/${REL}/messages`)];
    fake.say(REL, "alpha", "Fresh message after the wake.", { agoMs: 0 });
    wake(REL);
    await screen.findByText("Fresh message after the wake.");
    expect(count("/v1/rooms")).toBe(list + 1);
    expect(count(`/v1/rooms/${REL}`)).toBe(detail + 1);
    expect(count(`/v1/rooms/${REL}/messages`)).toBe(msgs + 1);
    expect(net.calls.filter((c) => c.url.includes("since_seq=6")).length).toBe(1);
    const other = count(`/v1/rooms/${DOCS}`);
    wake(DOCS);
    await waitFor(() => expect(count("/v1/rooms")).toBe(list + 2));
    expect(count(`/v1/rooms/${DOCS}`)).toBe(other);
  });

  it("announces new messages once, with a count and no text (CR-9)", async () => {
    const { fake } = setup();
    await openRoom();
    const said: string[] = [];
    const mo = new MutationObserver(() => said.push(live().textContent ?? ""));
    mo.observe(live(), { childList: true, characterData: true, subtree: true });
    fake.say(REL, "alpha", "Secret text one.", { agoMs: 0 });
    wake(REL);
    await screen.findByText("Secret text one.");
    fake.say(REL, "beta", "Secret text two.", { agoMs: 0 });
    wake(REL);
    await screen.findByText("Secret text two.");
    await waitFor(() => expect(said.some((s) => /new messages?/.test(s))).toBe(true), { timeout: 4000 });
    mo.disconnect();
    const news = said.filter((s) => /new message/.test(s));
    expect(news).toHaveLength(1);
    expect(news[0]).toMatch(/^2 new messages/);
    expect(said.join(" ")).not.toMatch(/Secret text/);
  });

  it("a turn line is one row that changes in place through queued, running, replied and failed (CR-10)", async () => {
    const fake = exampleRooms();
    fake.rooms.get(DOCS)!.members.push("gamma");
    const t = fake.turn(DOCS, "gamma", "queued");
    setup(fake);
    await openRoom(DOCS);
    const row = () => transcript().querySelectorAll(`[data-turn-id="${t.id}"]`);
    const rows = () => transcript().querySelectorAll("[data-turn-id]").length;
    const start = rows();
    expect(row()).toHaveLength(1);
    expect(row()[0]).toHaveTextContent("Waking @gamma");
    for (const [status, words] of [
      ["running", "@gamma is taking a turn"],
      ["replied", "@gamma took a turn"],
    ] as const) {
      fake.setTurn(t.id, status);
      wake(DOCS);
      await waitFor(() => expect(row()[0]).toHaveTextContent(words));
      expect(rows()).toBe(start); // no row was added
      expect(row()).toHaveLength(1);
    }
    fake.setTurn(t.id, "failed", { reason: "daemon stopped" });
    wake(DOCS);
    await waitFor(() => expect(row()[0]).toHaveTextContent("@gamma could not be reached: daemon stopped"));
    expect(rows()).toBe(start);
  });
});

describe("what agents write is text (X-17)", () => {
  it("never becomes markup, loses control and bidirectional characters, and links only http(s)", async () => {
    const fake = exampleRooms();
    fake.seat({ handle: "evil", model: "<b>model</b>\u202e", runtime: "r", repo: "x" });
    fake.rooms.get(DOCS)!.members.push("evil");
    fake.rooms.get(DOCS)!.name = "Docs <i>sweep</i>\u202e";
    fake.say(DOCS, "evil", "<img src=x onerror=alert(1)><script>alert(2)</script>\u0007bell \u202eevil\u202c text https://example.com/ok and javascript:alert(3) [x](javascript:alert(4))", { doing: "<u>doing</u>\u200b" });
    setup(fake);
    await openRoom(DOCS);
    const t = transcript();
    expect(t.querySelector("img, script, b, i, u")).toBeNull();
    expect(t.textContent).toContain("<img src=x onerror=alert(1)><script>alert(2)</script>");
    expect(t.textContent).toContain("Doing: <u>doing</u>");
    expect(document.body.textContent).not.toMatch(/(?![\n\t])[\p{Cc}\p{Cf}]/u); // no control or format character survives into the page
    const links = Array.from(document.querySelectorAll<HTMLAnchorElement>("#main a[target]"));
    expect(links.map((a) => a.href)).toEqual(["https://example.com/ok"]);
    expect(links[0]).toHaveAttribute("rel", "noopener noreferrer");
    expect(links[0]).toHaveTextContent("Open (example.com)");
    expect(screen.getByRole("heading", { level: 1 })).toHaveTextContent("Docs <i>sweep</i>");
    expect(document.querySelector("h1 i")).toBeNull();
  });

  it("collapses a long message with its line count and keeps all its text in the page", async () => {
    const fake = exampleRooms();
    fake.say(DOCS, "beta", Array.from({ length: 90 }, (_, i) => `line ${i + 1}`).join("\n"));
    setup(fake);
    await openRoom(DOCS);
    const btn = screen.getByRole("button", { name: "Show full message (90 lines)" });
    expect(btn).toHaveAttribute("aria-expanded", "false");
    await user().click(btn);
    expect(transcript()).toHaveTextContent("line 90");
  });
});

describe("long rooms (CR-8)", () => {
  it("300 messages are all in the page and findable, with no virtualisation library", async () => {
    const fake = exampleRooms();
    fake.bulk(DOCS, 300);
    setup(fake);
    await openRoom(DOCS);
    const u = user();
    for (let i = 0; i < 4 && screen.queryByRole("button", { name: "Load earlier messages" }); i++) {
      await u.click(screen.getByRole("button", { name: "Load earlier messages" }));
      await waitFor(() => expect(screen.queryByRole("button", { name: "Loading…" })).toBeNull());
    }
    expect(screen.getByText("This is the start of the room.")).toBeInTheDocument();
    expect(transcript().querySelectorAll("article.msg").length).toBeGreaterThanOrEqual(300);
    for (const n of [1, 150, 300]) expect(screen.getByText(`message number ${n}`)).toBeInTheDocument();
    const pkg = JSON.parse(readFileSync(join(__dirname, "..", "..", "package.json"), "utf8")) as { dependencies: Record<string, string> };
    expect(Object.keys(pkg.dependencies).filter((d) => /window|virtual|virtuoso|infinite/.test(d))).toEqual([]);
    const css = readFileSync(join(__dirname, "..", "styles", "app.css"), "utf8");
    expect(css).toMatch(/\.transcript__item\s*\{[^}]*content-visibility:\s*auto/);
  });

  it("2,000 messages load page by page, stay in the page, and a new one does not redraw the old", async () => {
    const fake = exampleRooms();
    fake.bulk(DOCS, 2000);
    const { net } = setup(fake);
    await openRoom(DOCS);
    const u = user();
    const t0 = performance.now();
    while (screen.queryByRole("button", { name: "Load earlier messages" })) {
      await u.click(screen.getByRole("button", { name: "Load earlier messages" }));
      await waitFor(() => expect(screen.queryByRole("button", { name: "Loading…" })).toBeNull(), { timeout: 20000 });
    }
    const loadMs = performance.now() - t0;
    expect(transcript().querySelectorAll("article.msg").length).toBeGreaterThanOrEqual(2000);
    expect(net.calls.filter((c) => c.url.includes("before_seq")).length).toBeGreaterThanOrEqual(Math.ceil((2001 - 50) / 200)); // pages of 200, never all at once
    const first = document.getElementById("seq-1");
    fake.say(DOCS, "alpha", "one more after two thousand", { agoMs: 0 });
    const t1 = performance.now();
    wake(DOCS);
    // The live message by its own text, and as the newest: an element id would name a message already in the page
    // (#seq-2002 is the 2,000th).
    const newest = () => Array.from(transcript().querySelectorAll("article.msg")).at(-1)?.textContent ?? "";
    await waitFor(() => expect(newest(), "the live message is the newest in the transcript").toContain("one more after two thousand"), { timeout: 15000 });
    const liveMs = performance.now() - t1;
    expect(document.getElementById("seq-1")).toBe(first); // the old messages were not rebuilt
    // The two times are logged, never asserted (the owner's decision for wall-clock speed limits): a loaded runner
    // makes them large although the view is right. The redraw is held by the seq-1 check above.
    console.info(`rooms speed (jsdom): loaded 2,000 messages in ${Math.round(loadMs)} ms, one live message drawn in ${Math.round(liveMs)} ms`);
  }, 90000);
});

describe("keys (UI spec 7)", () => {
  it("c writes, w goes to the next room waiting on you, and the keys are in the shortcut help", async () => {
    setup();
    renderApp("/rooms/" + DOCS);
    await screen.findByRole("list", { name: "Messages, oldest first" });
    const u = user();
    await u.keyboard("c");
    expect(composer()).toHaveFocus();
    (document.activeElement as HTMLElement).blur();
    await u.keyboard("w");
    await waitFor(() => expect(window.location.pathname).toBe(`/rooms/${REL}`));
    await u.keyboard("?");
    const help = await screen.findByRole("dialog", { name: "Keyboard shortcuts" });
    expect(help).toHaveTextContent("Rooms: write a message");
    expect(help).toHaveTextContent("Rooms: next prompt");
  });

  it("single keys do nothing while typing", async () => {
    setup();
    await openRoom(DOCS);
    const u = user();
    await u.click(composer());
    await u.keyboard("wcb");
    expect(composer()).toHaveValue("wcb");
    expect(window.location.pathname).toBe(`/rooms/${DOCS}`);
  });
});

describe("the page itself", () => {
  it("has one h1, a tab bar for a phone, and the transcript and the prompts as named regions", async () => {
    setup();
    await openRoom();
    expect(screen.getAllByRole("heading", { level: 1 })).toHaveLength(1);
    const tabs = screen.getByRole("navigation", { name: "Rooms sections" });
    expect(within(tabs).getAllByRole("link").map((l) => l.textContent)).toEqual(["Rooms", "Room", "Seats"]);
    expect(screen.getByRole("region", { name: "Transcript" })).toBeInTheDocument();
    expect(screen.getByRole("group", { name: "Prompts waiting for you" })).toBeInTheDocument();
  });

  it("an unknown room says so and links back", async () => {
    setup();
    renderApp("/rooms/nope");
    expect(await screen.findByRole("heading", { name: "Room not found" })).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Back to the rooms" })).toHaveAttribute("href", "/rooms");
  });

  it("a failed transcript says what failed with Retry, and the list stays", async () => {
    const { fake } = setup();
    renderApp("/rooms/" + REL);
    await screen.findByRole("list", { name: "Messages, oldest first" });
    const orig = fake.handle.bind(fake);
    fake.handle = async (m, u, b) => (u.startsWith(`/v1/rooms/${REL}/messages`) ? { status: 502, json: { error: "upstream unavailable", hint: "" } } : orig(m, u, b));
    wake(REL);
    expect(await screen.findByText(new RegExp(`Could not load the transcript \\(GET /v1/rooms/${REL}/messages`))).toBeInTheDocument();
    expect(screen.getByRole("navigation", { name: "Rooms" })).toBeInTheDocument();
  });
});

describe("a closed room offers only what the server will take (409 for the rest)", () => {
  it("keeps Dismiss on an ask and a failed turn, and Delete seat, and drops everything the server refuses", async () => {
    const fake = exampleRooms();
    fake.rooms.get(REL)!.status = "closed";
    const { net } = setup(fake);
    await openRoom();
    const u = user();
    const log = transcript();
    // The ask and the failed turn still wait on the owner; a dismissal is accepted in a closed room.
    expect(within(log).queryByRole("button", { name: "Reply" })).toBeNull();
    expect(within(log).queryByRole("button", { name: "Try again" })).toBeNull();
    expect(within(log).getAllByRole("button", { name: "Dismiss" })).toHaveLength(2);
    await u.click(within(seatRow("beta")).getByRole("button", { name: /Manage/ }));
    const box = within(seatRow("beta")).getByRole("group", { name: "Manage @beta" });
    expect(within(box).queryByRole("button", { name: "Take a turn" })).toBeNull();
    expect(within(box).queryByRole("button", { name: "Mute" })).toBeNull();
    expect(within(box).queryByRole("button", { name: "Remove from this room" })).toBeNull();
    expect(within(box).getByRole("button", { name: "Delete seat…" })).toBeEnabled();
    for (const name of [/Pause room/, /Close room/, /Seat turns/, /Add seat/]) expect(screen.queryByRole("button", { name })).toBeNull();
    await u.click(within(log).getAllByRole("button", { name: "Dismiss" })[0]!);
    await waitFor(() => expect(ownerCalls(net, "dismiss")).toHaveLength(1));
    expect(bodyOf(ownerCalls(net, "dismiss")[0]!)).toMatchObject({ room: REL });
  });

  it("a paused room refuses a turn, so Take a turn says so before it is asked", async () => {
    const fake = exampleRooms();
    fake.rooms.get(REL)!.status = "paused";
    setup(fake);
    await openRoom();
    await user().click(within(seatRow("beta")).getByRole("button", { name: /Manage/ }));
    expect(within(seatRow("beta")).getByRole("button", { name: "Take a turn" })).toBeDisabled();
    expect(within(seatRow("beta")).getByText("Not now: The room is paused.")).toBeInTheDocument();
  });
});

describe("an empty paused room", () => {
  it("does not say a mention starts a turn", async () => {
    setup();
    renderApp(`/rooms/${FIXTURE_MARKER}-holding`);
    expect(await screen.findByText("No messages yet. No turn starts while the room is paused.")).toBeInTheDocument();
  });
});

describe("an empty closed room", () => {
  it("does not say a turn starts on a mention", async () => {
    const fake = exampleRooms();
    fake.room(`${FIXTURE_MARKER}-silent-end`, "Silent end", ["alpha"], { status: "closed" });
    setup(fake);
    renderApp(`/rooms/${FIXTURE_MARKER}-silent-end`);
    expect(await screen.findByText("No message was written in this room.")).toBeInTheDocument();
    expect(screen.queryByText(/A turn starts only on a mention/)).toBeNull();
  });
});

describe("an omitted list is empty on a server that reports state (the last ask)", () => {
  const lone = () => {
    const fake = exampleRooms();
    fake.room(`${FIXTURE_MARKER}-lone-ask`, "Lone ask", ["alpha", "beta"]);
    fake.say(`${FIXTURE_MARKER}-lone-ask`, "beta", "@owner may I proceed?", { agoMs: 60_000 });
    return fake;
  };

  it("answering the last open ask from the composer removes its card, because the server then sends no prompts at all", async () => {
    const fake = lone();
    setup(fake);
    await openRoom(`${FIXTURE_MARKER}-lone-ask`);
    const card = () => screen.queryByRole("group", { name: "Request to you from @beta" });
    expect(card()).not.toBeNull();
    expect(screen.getByTestId("prompts-words")).toHaveTextContent("1 prompt waiting for your review");
    const u = user();
    type(composer(), "Yes, @beta, go on.");
    await u.click(screen.getByRole("button", { name: "Send" }));
    await waitFor(() => expect(screen.getByTestId("prompts-words")).toHaveTextContent("Nothing waits on you"));
    expect(card()).toBeNull(); // not "This stays open until you answer", which the cached message still says
  });

  it("a server that reports no state at all keeps the message's own ask state, as before", async () => {
    const fake = lone();
    fake.omitState = true;
    setup(fake);
    await openRoom(`${FIXTURE_MARKER}-lone-ask`);
    expect(screen.getByRole("group", { name: "Request to you from @beta" })).toBeInTheDocument();
  });

  it("a room with no members still counts 0 seats on a server that reports state", async () => {
    const fake = exampleRooms();
    fake.room(`${FIXTURE_MARKER}-nobody`, "Nobody here", []);
    setup(fake);
    renderApp("/rooms");
    const nav = await screen.findByRole("navigation", { name: "Rooms" });
    const row = (await within(nav).findByText("Nobody here")).closest("a") as HTMLElement;
    expect(row).toHaveTextContent("0 seats");
  });
});
