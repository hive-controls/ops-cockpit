import { parseMentions } from "./mentions";
import { describe, expect, it } from "vitest";
import type { RoomMessageRecord, SeatInfo } from "../generated/cockpitapi";
import { applyView, buildItems } from "./items";
import {
  DEFAULT_VIEW,
  effectLine,
  groupRooms,
  mentionAtCaret,
  overMessageLimit,
  ownerCommand,
  parseRoomsParams,
  starterWords,
  promptViews,
  roomHref,
  roomStateView,
  roomsSearchString,
  seatStateView,
  sortSeats,
  stateDetailWords,
  suggestMentions,
  takeTurnBlock,
  turnLine,
  utf8Bytes,
} from "./model";

const seat = (handle: string, state?: string, model = "model-x"): SeatInfo => ({ handle, model, ...(state ? { state } : {}) });

describe("room state", () => {
  it("reads state, falls back to the stored status for an older server, and never guesses", () => {
    expect(roomStateView({ state: "waiting", status: "open" }).word).toBe("Waiting on you");
    // "open" alone says nothing about whether something waits, so it is not called Quiet.
    expect(roomStateView({ status: "open" })).toMatchObject({ kind: "open", word: "Open · state not reported" });
    expect(roomStateView({ status: "paused" }).kind).toBe("paused");
    expect(roomStateView({ status: "closed" }).kind).toBe("closed");
    expect(roomStateView({}).kind).toBe("not-reported");
    const odd = roomStateView({ state: "sleeping" });
    expect(odd).toMatchObject({ kind: "unrecognised", word: "Unrecognised state", raw: "sleeping" });
  });
  it("sorts waiting, working, quiet, paused; by name; empty groups left out", () => {
    const g = groupRooms([
      { id: "a", name: "Zulu", state: "quiet" },
      { id: "b", name: "alpha", state: "waiting" },
      { id: "c", name: "Bravo", state: "waiting" },
      { id: "d", name: "Mid", state: "paused" },
    ]);
    expect(g.map((x) => [x.title, x.rooms.map((r) => r.id)])).toEqual([
      ["Waiting on you", ["b", "c"]],
      ["Quiet", ["a"]],
      ["Paused", ["d"]],
    ]);
  });
});

describe("seats", () => {
  it("a seat without a state is not reported, never idle (CR-7)", () => {
    expect(seatStateView({}).kind).toBe("not-reported");
    expect(seatStateView({ state: "idle" }).word).toBe("Idle");
    expect(seatStateView({ state: "dreaming" })).toMatchObject({ kind: "unrecognised", raw: "dreaming" });
  });
  it("sorts working, waking, unreachable, idle, empty, muted, then by handle", () => {
    const order = sortSeats([seat("m", "muted"), seat("e", "empty"), seat("i2", "idle"), seat("i1", "idle"), seat("u", "unreachable"), seat("w", "waking"), seat("k", "working"), seat("n")]);
    expect(order.map((s) => s.handle)).toEqual(["k", "w", "u", "i1", "i2", "e", "m", "n"]);
  });
  it("explains the two waking details and passes anything else through", () => {
    expect(stateDetailWords("daemon not answering")).toMatch(/45 seconds/);
    expect(stateDetailWords("not checking")).toMatch(/45 seconds/);
    expect(stateDetailWords("something new")).toBe("something new");
    expect(stateDetailWords(undefined)).toBeUndefined();
  });
  it("Take a turn is blocked with the reason of the design", () => {
    expect(takeTurnBlock({ state: "empty" }, false)).toBe("No session on this seat");
    expect(takeTurnBlock({ state: "muted" }, false)).toBe("Muted");
    expect(takeTurnBlock({ state: "working" }, false)).toBe("Already working");
    expect(takeTurnBlock({ state: "waking" }, false)).toBe("Already working");
    expect(takeTurnBlock({ state: "idle" }, false)).toBeUndefined();
    expect(takeTurnBlock({ state: "idle" }, true)).toBe("The room is paused"); // the server refuses a turn in a paused room
  });
});

describe("turn lines", () => {
  it("says each status in the design's words", () => {
    expect(turnLine({ status: "queued", seat: "x" }, "t3").text).toBe("Waking @x");
    expect(turnLine({ status: "queued", seat: "x" }, "poll").text).toBe("Waiting for @x to check in");
    expect(turnLine({ status: "running", seat: "x" }).text).toBe("@x is taking a turn");
    expect(turnLine({ status: "replied", seat: "x" }).text).toBe("@x took a turn");
    expect(turnLine({ status: "silent", seat: "x" }).text).toBe("@x read it and posted nothing");
    expect(turnLine({ status: "queued", seat: "x", trigger: "owner" }).text).toBe("Waking @x (you asked)");
    expect(turnLine({ status: "running", seat: "x", trigger: "mention" }).text).toBe("@x is taking a turn");
    expect(turnLine({ status: "replied", seat: "x", trigger: "owner", reason: "the room was closed" }).text).toBe("@x took a turn (you asked)"); // a close that ended a turn after a reply does not hide the reply
    expect(turnLine({ status: "silent", seat: "x", reason: "the room was closed" }).text).toBe("@x's turn ended: the room was closed"); // a close ends a running turn as a pass, and says so
    expect(turnLine({ status: "skipped", seat: "x" }).text).toBe("@x had already read this");
    expect(turnLine({ status: "failed", seat: "x", reason: "timed out" })).toMatchObject({ text: "@x could not be reached: timed out", failed: true, ended: true });
    expect(turnLine({ status: "cancelled", seat: "x", reason: "the room was paused" }).text).toBe("the room was paused");
    expect(turnLine({ status: "weird", seat: "x" }).text).toMatch(/not one this app knows/);
  });
});

describe("prompts", () => {
  it("orders them as they sit in the transcript, with the budget last", () => {
    const v = promptViews(
      [{ kind: "budget", seat: "c" }, { kind: "failed", turn_id: 9, seat: "b" }, { kind: "ask", seq: 12, seat: "a" }, { kind: "ask", seq: 3, seat: "d" }],
      (id) => (id === 9 ? 7 : undefined),
    );
    expect(v.map((p) => p.words)).toEqual(["@d asks", "@b could not be reached", "@a asks", "@c was not woken: seat turns are spent"]);
  });
});

describe("the composer's rules", () => {
  it("counts bytes, not characters, and accepts exactly the limit", () => {
    expect(utf8Bytes("é")).toBe(2);
    expect(overMessageLimit("a".repeat(16384))).toBe(false);
    expect(overMessageLimit("a".repeat(16385))).toBe(true);
    expect(overMessageLimit("é".repeat(8193))).toBe(true);
    expect(overMessageLimit("é".repeat(8192))).toBe(false);
  });
  it("finds mentions as the server does: not inside words, paths or addresses, lower-cased, once each", () => {
    expect(parseMentions("hi @alpha and @Beta, @alpha again; mail me@host.example, path /x/@gamma, a@b, @a")).toEqual(["alpha", "beta"]);
    expect(parseMentions("(@delta) and\n@epsilon")).toEqual(["delta", "epsilon"]);
  });
  const members = [seat("alpha", "idle", "model-x"), seat("beta", "idle", "model-y"), seat("gamma", "muted"), seat("delta", "empty"), seat("eps", "working")];
  const base = { members, budget: 6, used: 2, paused: false };
  it("names each seat and its model, or says no seat will take a turn (CR-4)", () => {
    expect(effectLine({ ...base, text: "hello" }).text).toMatch(/^No seat will take a turn\./);
    expect(effectLine({ ...base, text: "@alpha go" }).text).toMatch(/^@alpha \(model-x\) takes a turn\./);
    expect(effectLine({ ...base, text: "@alpha @beta go" })).toMatchObject({ starts: ["alpha", "beta"] });
    expect(effectLine({ ...base, text: "@alpha @beta go" }).text).toMatch(/^@alpha \(model-x\) and @beta \(model-y\) take a turn\./);
    expect(effectLine({ ...base, text: "@owner @alpha" }).starts).toEqual(["alpha"]);
  });
  it("says why a mention starts nothing, and what sending does to the budget", () => {
    const e = effectLine({ ...base, text: "@gamma @delta @eps @ghost " }).text;
    expect(e).toContain("No seat will take a turn.");
    expect(e).toContain("@gamma is muted; @delta has no session to wake; @eps already has a turn waiting; @ghost is not in this room.");
    expect(e).toContain("Seat turns: 4 of 6 left now; sending sets them back to 6.");
    expect(effectLine({ ...base, text: "@alpha", paused: true })).toMatchObject({ starts: [], text: expect.stringMatching(/paused: your message is recorded and no seat takes a turn/) });
    expect(effectLine({ ...base, budget: undefined, used: undefined, text: "x" }).text).not.toMatch(/Seat turns/);
  });
  it("does not report a handle still being typed as a seat that is not in the room", () => {
    expect(effectLine({ ...base, text: "@alpha and @gam" }).text).toMatch(/^@alpha \(model-x\) takes a turn\.(?! @gam)/);
    expect(effectLine({ ...base, text: "@alpha and @gam" }).text).not.toContain("not in this room");
    expect(effectLine({ ...base, text: "@alpha and @gam " }).text).toContain("@gam is not in this room");
    expect(effectLine({ ...base, text: "@beta" }).starts).toEqual(["beta"]); // a complete handle at the end is a mention
  });
  it("counts only the first eight mentions", () => {
    const many = Array.from({ length: 10 }, (_, i) => `@s${i}x`).join(" ");
    const m = Array.from({ length: 10 }, (_, i) => seat(`s${i}x`, "idle"));
    const e = effectLine({ ...base, members: m, text: many });
    expect(e.starts).toHaveLength(8);
    expect(e.text).toContain("Only the first 8 mentions count");
  });
  it("suggests members for the mention at the caret and never @owner", () => {
    expect(mentionAtCaret("ask @al", 7)).toEqual({ start: 4, query: "al" });
    expect(mentionAtCaret("ask @al later", 7)).toEqual({ start: 4, query: "al" });
    expect(mentionAtCaret("mail me@al", 10)).toBeNull();
    expect(mentionAtCaret("no mention", 5)).toBeNull();
    expect(suggestMentions(members, "").map((m) => m.handle)).toEqual(["alpha", "beta", "gamma", "delta", "eps"]);
    expect(suggestMentions(members, "be").map((m) => m.handle)).toEqual(["beta"]);
    expect(suggestMentions([seat("owner"), seat("ownerish")], "ow").map((m) => m.handle)).toEqual(["ownerish"]);
  });
});

describe("who starts an invited agent", () => {
  it("names the machine, and the model or T3's default", () => {
    expect(starterWords({ auto_start: true, machine_id: "m1", provider: "p", model: "x" })).toBe("opskit on m1 will start this agent (p x).");
    expect(starterWords({ auto_start: true, machine_id: "m1" })).toBe("opskit on m1 will start this agent with T3's default model.");
    expect(starterWords({ machine_id: "m1" })).toBe("You or the lead start it with its start line.");
  });
});

describe("commands (the TerminalCommand rule)", () => {
  it("a value that is not command-safe becomes its placeholder", () => {
    expect(ownerCommand.pause("room-1", true)).toBe("opskit room owner pause --room room-1");
    expect(ownerCommand.pause("room-1", false)).toBe("opskit room owner pause --room room-1 --off");
    expect(ownerCommand.forceTurn('x"; rm -rf ~ #', "alpha")).toBe("opskit room owner force-turn --room <room> --seat alpha");
    expect(ownerCommand.mute("r", "$(whoami)", false)).toBe("opskit room owner mute --room r --seat <seat> --off");
    expect(ownerCommand.setBudget("r", undefined)).toBe("opskit room owner set-budget --room r --budget <n>");
    expect(ownerCommand.setBudget("r", 4)).toBe("opskit room owner set-budget --room r --budget 4");
    expect(ownerCommand.create({})).toBe("opskit room owner create --name <name>");
    expect(ownerCommand.create({ name: "Release review" })).toBe("opskit room owner create --name 'Release review'");
    expect(ownerCommand.create({ name: "it's", purpose: "$(id)" })).toBe("opskit room owner create --name <name> --purpose '$(id)'");
    // every field the dialog sends is in the command
    expect(ownerCommand.create({ name: "Docs sweep", purpose: "Fix links.", members: ["alpha", "beta"], budget: 4, listed: true })).toBe(
      "opskit room owner create --name 'Docs sweep' --purpose 'Fix links.' --member alpha --member beta --budget 4 --listed",
    );
    expect(ownerCommand.create({ name: "x y", members: ["al pha"], budget: 6 })).toBe("opskit room owner create --name 'x y' --member <seat> --budget 6");
    expect(ownerCommand.send("r")).toBe("opskit room owner send --room r --text <message>");
    expect(ownerCommand.send("r", "Status, please")).toBe("opskit room owner send --room r --text 'Status, please'");
  });
});

describe("the address", () => {
  it("keeps filters and the seats panel in the URL and leaves defaults out", () => {
    expect(roomsSearchString(DEFAULT_VIEW)).toBe("");
    const v = parseRoomsParams("?only=owner&turns=hide&seat=alpha&seats=1");
    expect(v).toEqual({ ownerOnly: true, hideTurns: true, seat: "alpha", seats: true });
    expect(roomHref("a b", v)).toBe("/rooms/a%20b?only=owner&turns=hide&seat=alpha&seats=1");
    expect(parseRoomsParams("?seat=%3Cb%3E").seat).toBe("");
  });
});

describe("transcript items", () => {
  const at = (min: number) => new Date(Date.parse("2026-12-14T12:00:00Z") + min * 60_000).toISOString();
  const m = (seq: number, author: string, min: number, o: Partial<RoomMessageRecord> = {}): RoomMessageRecord => ({ seq, author, at: at(min), body: `m${seq}`, kind: author === "owner" ? "owner" : "seat", ...o });
  it("groups one writer within three minutes, breaks on another writer, a longer wait, a gap and a day", () => {
    const items = buildItems([m(1, "a", 0), m(2, "a", 2), m(3, "b", 3), m(4, "b", 7), m(5, "b", 50), m(6, "b", 60 * 30)], undefined);
    const kinds = items.map((i) => (i.kind === "message" ? `${i.m.seq}${i.header ? "H" : ""}` : i.kind));
    expect(kinds[0]).toBe("day");
    expect(kinds.slice(1, 6)).toEqual(["1H", "2", "3H", "4H", "gap"]);
    expect(kinds[6]).toBe("5H");
    expect(kinds.includes("day")).toBe(true);
    expect(items.filter((i) => i.kind === "day").length).toBe(2);
    expect(items.find((i) => i.kind === "gap")).toMatchObject({ label: expect.stringMatching(/^— .+ later —$/) });
  });
  it("one row per turn however many lines name it, and the divider before the first message above last seen", () => {
    const sys = (seq: number, turn: number): RoomMessageRecord => ({ seq, kind: "system", body: "x", turn_id: turn, at: at(seq) });
    const items = buildItems([m(1, "a", 0), sys(2, 7), sys(3, 7), m(4, "a", 4), sys(5, 0 as number)], 3);
    expect(items.filter((i) => i.kind === "turn")).toHaveLength(1);
    expect(items.filter((i) => i.kind === "note")).toHaveLength(2);
    const at4 = items.findIndex((i) => i.kind === "message" && i.m.seq === 4);
    expect(items[at4 - 1]?.kind).toBe("unread");
    expect(items.filter((i) => i.kind === "unread")).toHaveLength(1);
    expect(buildItems([m(1, "a", 0)], undefined).some((i) => i.kind === "unread")).toBe(false);
  });
  it("filters keep what waits on the owner", () => {
    const all = [m(1, "owner", 0), m(2, "a", 1), m(3, "a", 2, { mentions: ["owner"], ask: "open" }), { seq: 4, kind: "system", turn_id: 5, body: "Waking", at: at(3) } as RoomMessageRecord, m(5, "b", 4)];
    expect(applyView(all, { ...DEFAULT_VIEW, ownerOnly: true }).map((x) => x.seq)).toEqual([1, 3]);
    expect(applyView(all, { ...DEFAULT_VIEW, hideTurns: true }).map((x) => x.seq)).toEqual([1, 2, 3, 5]);
    expect(applyView(all, { ...DEFAULT_VIEW, hideTurns: true }, (x) => x.turn_id === 5).map((x) => x.seq)).toEqual([1, 2, 3, 4, 5]);
    expect(applyView(all, { ...DEFAULT_VIEW, seat: "b" }).map((x) => x.seq)).toEqual([5]);
  });
});
