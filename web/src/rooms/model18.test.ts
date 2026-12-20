// Contract 1.8 rules of the rooms screen, as pure functions: what a message with @all or a shown name will do, the
// discussion's state as of a moment (with the end the server derives on read), its words, and how a seat is named.
import { describe, expect, it } from "vitest";
import type { RoomDiscussion, SeatInfo } from "../generated/cockpitapi";
import { DEFAULT_DISCUSSION_MINUTES, DISCUSSION_MINUTES, discussionEndWords, discussionLabel, discussionNextEnd, discussionOn, discussionOnWords, discussionView, effectLine, seatName, suggestMentions } from "./model";

const seat = (handle: string, state?: string, extra: Partial<SeatInfo> = {}): SeatInfo => ({ handle, model: "model-x", ...(state ? { state } : {}), ...extra });
const members = [seat("alpha", "idle"), seat("beta", "idle"), seat("gamma", "muted"), seat("delta", "empty"), seat("eps", "waking"), seat("zeta", "unreachable")];
const base = { members, budget: 6, used: 2, paused: false };
const MIN = 60_000;
const T0 = Date.parse("2026-12-14T12:00:00Z");
const iso = (ms: number) => new Date(ms).toISOString();
const d = (o: Partial<RoomDiscussion> & { untilMin?: number; awayMin?: number }): RoomDiscussion => ({ until: iso(T0 + (o.untilMin ?? 30) * MIN), away_at: iso(T0 + (o.awayMin ?? 15) * MIN), turns_used: o.turns_used ?? 0, ...(o.ended_reason ? { ended_reason: o.ended_reason } : {}) });

describe("@all in the preview (rooms.all)", () => {
  it("without the capability it is a name like any other, as before", () => {
    expect(effectLine({ ...base, text: "@all go " }).text).toMatch(/^No seat will take a turn\. @all is not in this room\./);
  });
  it("counts first, then the members it cannot wake; a seat with a turn waiting is counted apart", () => {
    const e = effectLine({ ...base, all: true, text: "@all please read" });
    expect(e.text).toMatch(/^@all wakes 3 seats; 1 already has a turn waiting\. Not woken: @gamma \(muted\), @delta \(no session\)\. Seat turns:/);
    expect(e.starts).toEqual(["alpha", "beta", "zeta"]);
  });
  it("names the word the owner typed: @here says @here, and a text with both says @all", () => {
    expect(effectLine({ ...base, all: true, text: "@here hi" }).text).toMatch(/^@here wakes 3 seats/);
    expect(effectLine({ ...base, all: true, text: "@here and @all hi" }).text).toMatch(/^@all wakes 3 seats/);
    expect(effectLine({ ...base, all: true, text: "@all and @here hi" }).text).toMatch(/^@all wakes 3 seats/);
    expect(effectLine({ ...base, all: true, text: "hi @here" }).text).toMatch(/^@here wakes 3 seats/);
    expect(effectLine({ ...base, members: [seat("eps", "working")], all: true, text: "@here x" }).text).toMatch(/^@here wakes no seat; 1 already has a turn waiting\./);
  });
  it("a mention it reaches adds nothing, one it cannot reach is named once, an unknown one is still noted, and it is not one of the 8", () => {
    const e = effectLine({ ...base, all: true, text: "@alpha @gamma @ghost @all" });
    expect(e.text).toContain("@all wakes 3 seats; 1 already has a turn waiting. Not woken: @gamma (muted), @delta (no session). @ghost is not in this room.");
    expect(e.text.match(/@gamma/g)).toHaveLength(1);
    const many = Array.from({ length: 8 }, (_, i) => `@s${i}x`).join(" ");
    expect(effectLine({ ...base, members: Array.from({ length: 8 }, (_, i) => seat(`s${i}x`, "idle")), all: true, text: `${many} @all` }).text).not.toContain("only the first");
  });
  it("@all typed last, with nothing after it, already counts: a send at that moment wakes them", () => {
    expect(effectLine({ ...base, all: true, text: "read this @all" }).text).toMatch(/^@all wakes 3 seats/);
    expect(effectLine({ ...base, all: true, text: "read this @al" }).text).toMatch(/^No seat will take a turn\./);
  });
  it("wakes no one in a paused room, and a room whose members all have a turn waiting says so", () => {
    expect(effectLine({ ...base, all: true, paused: true, text: "@all" })).toMatchObject({ starts: [], text: expect.stringMatching(/^The room is paused/) });
    expect(effectLine({ ...base, members: [seat("eps", "working")], all: true, text: "@all x" }).text).toMatch(/^@all wakes no seat; 1 already has a turn waiting\./);
  });
  it("a state not reported is not judged: the member is counted", () => {
    expect(effectLine({ ...base, members: [seat("a1"), seat("a2")], all: true, text: "@all x" }).text).toMatch(/^@all wakes 2 seats\./);
  });
});

describe("shown names (rooms.alias)", () => {
  const named = [seat("alpha", "idle", { alias: "loader" }), seat("beta", "idle")];
  it("a mention of a shown name wakes no one and says which handle to write", () => {
    expect(effectLine({ ...base, members: named, alias: true, text: "@loader look " }).text).toMatch(/^No seat will take a turn\. loader is the shown name of @alpha: write @alpha to wake it\./);
    expect(effectLine({ ...base, members: named, alias: true, text: "@loader look " }).starts).toEqual([]);
    expect(effectLine({ ...base, members: named, alias: true, text: "look @loader" }).text).toContain("loader is the shown name of @alpha");
    // Without the capability: as before, a name that is not in the room.
    expect(effectLine({ ...base, members: named, text: "@loader look " }).text).toContain("@loader is not in this room");
  });
  it("a shown name is shown as written, also at the start of a sentence; other notes still start with a capital", () => {
    const chair = [seat("coord", "idle", { alias: "chair" })];
    const e = effectLine({ ...base, members: chair, alias: true, paused: true, budget: undefined, used: undefined, text: "@chair hi" });
    expect(e.text).toBe("The room is paused: your message is recorded and no seat takes a turn. chair is the shown name of @coord: write @coord to wake it.");
    // The same word as a sentence of its own: the text before it has no end to capitalise after.
    const alone = effectLine({ ...base, members: chair, alias: true, text: "@chair @ghost " });
    expect(alone.text).toContain("chair is the shown name of @coord: write @coord to wake it; @ghost is not in this room.");
    // A note that is not about a name is a sentence like any other.
    const many = Array.from({ length: 9 }, (_, i) => seat(`s${i}x`, "idle"));
    expect(effectLine({ ...base, members: many, text: many.map((m) => `@${m.handle}`).join(" ") }).text).toContain("Only the first 8 mentions count.");
    // A name that is not in the room is shown as typed, lower case kept.
    expect(effectLine({ ...base, text: "@ghost hi " }).text).toContain("@ghost is not in this room.");
  });
  it("suggestions offer a seat by its shown name and write its handle", () => {
    expect(suggestMentions(named, "loa").map((s) => s.handle)).toEqual([]);
    expect(suggestMentions(named, "loa", 6, true).map((s) => s.handle)).toEqual(["alpha"]);
  });
  it("names a seat by its shown name and its handle, or by the handle alone", () => {
    expect(seatName({ handle: "alpha", alias: "loader" }, true)).toEqual({ shown: "loader", handle: "@alpha" });
    expect(seatName({ handle: "alpha", alias: "loader" }, false)).toEqual({ handle: "@alpha" });
    expect(seatName({ handle: "alpha", alias: "  " }, true)).toEqual({ handle: "@alpha" });
  });
});

describe("the preview in a discussion (rooms.discussion)", () => {
  it("every other member that can answer gets a turn; mentions first; the line says only that (two lines at most on a phone)", () => {
    const plain = effectLine({ ...base, discussion: true, text: "thoughts?" });
    expect(plain.text).toBe("Discussion on: 3 seats get a turn.");
    expect(plain.starts).toEqual(["alpha", "beta", "zeta"]);
    const named = effectLine({ ...base, discussion: true, text: "@beta first" });
    expect(named.text).toBe("@beta (model-x) takes a turn. Discussion on: 2 other seats also get a turn.");
    // The budget line is the discussion dialog's to say; without a discussion it is as before.
    expect(effectLine({ ...base, text: "thoughts?" }).text).toBe("No seat will take a turn. Seat turns: 4 of 6 left now; sending sets them back to 6.");
    expect(named.starts).toEqual(["beta", "alpha", "zeta"]);
    expect(effectLine({ ...base, members: [seat("alpha", "idle"), seat("beta", "idle")], discussion: true, text: "@alpha @beta" }).text).toMatch(/Discussion on: no other seat gets a new turn\./);
    expect(effectLine({ ...base, members: [seat("eps", "working")], discussion: true, text: "x" }).text).toMatch(/^Discussion on: no seat gets a new turn\./);
  });
  it("with @all the discussion adds nothing, and a paused room says only that it is paused", () => {
    expect(effectLine({ ...base, all: true, discussion: true, text: "@all x" }).text).not.toContain("Discussion on:");
    expect(effectLine({ ...base, discussion: true, paused: true, text: "x" }).text).not.toMatch(/Discussion on|Sending counts/);
  });
});

describe("a discussion's state as of a moment", () => {
  it("none when the room never had one, or the server's time cannot be read", () => {
    expect(discussionView(undefined, T0)).toBeUndefined();
    expect(discussionView({ until: "soon", turns_used: 0 }, T0)).toBeUndefined();
  });
  it("on: until, the away time, the turns", () => {
    expect(discussionView(d({ turns_used: 4 }), T0)).toEqual({ on: true, until: T0 + 30 * MIN, awayAt: T0 + 15 * MIN, turnsUsed: 4 });
    expect(discussionOn(d({}), T0)).toBe(true);
  });
  it("a stored end reads in the owner's words", () => {
    const words: Record<string, string> = {
      time: "Discussion ended: its time was up.",
      away: "Discussion ended: you were away for 15 minutes.",
      turns: "Discussion ended: it reached 60 turns.",
      off: "Discussion ended: you turned it off.",
      paused: "Discussion ended: the room was paused.",
      closed: "Discussion ended: the room was closed.",
    };
    for (const [reason, text] of Object.entries(words)) {
      expect(discussionView(d({ ended_reason: reason }), T0)).toMatchObject({ on: false, reason, words: text, derived: false });
      expect(discussionEndWords(reason)).toBe(text);
    }
    expect(discussionEndWords("eclipse")).toBe('Discussion ended. The server gave the reason "eclipse", which this page does not know.');
  });
  it("the lazy end, by the server's rule: the earlier of until and away_at; the time at the same instant; 60 turns", () => {
    expect(discussionView(d({ awayMin: 15 }), T0 + 15 * MIN)).toMatchObject({ on: false, reason: "away", derived: true });
    expect(discussionView(d({ awayMin: 15 }), T0 + 15 * MIN - 1)).toMatchObject({ on: true });
    expect(discussionView(d({ untilMin: 10, awayMin: 15 }), T0 + 10 * MIN)).toMatchObject({ on: false, reason: "time" });
    expect(discussionView(d({ untilMin: 15, awayMin: 15 }), T0 + 15 * MIN)).toMatchObject({ on: false, reason: "time" });
    expect(discussionView({ until: iso(T0 + MIN), turns_used: 0 }, T0 + MIN)).toMatchObject({ on: false, reason: "time" });
    expect(discussionView(d({ turns_used: 60 }), T0)).toMatchObject({ on: false, reason: "turns", derived: true });
    // A stored end is what it says, whatever the clock.
    expect(discussionView(d({ ended_reason: "off" }), T0 + 60 * MIN)).toMatchObject({ reason: "off", derived: false });
  });
  it("the banner's words: the end, the away time when it comes first, and the turns of 60", () => {
    const clock = (ms: number) => `${(ms - T0) / MIN}m`;
    const on = discussionView(d({ turns_used: 12 }), T0) as Extract<ReturnType<typeof discussionView>, { on: true }>;
    expect(discussionOnWords(on, clock).head).toBe("Discussion on until 30m. It ends at 15m unless you write here. 12 of 60 turns used.");
    const late = discussionView(d({ untilMin: 10, awayMin: 15 }), T0) as typeof on;
    expect(discussionOnWords(late, clock).head).toBe("Discussion on until 10m. 0 of 60 turns used.");
  });
  it("the compact control's words: the end and turns while on (the away time on a wide screen), the short reason after", () => {
    const clock = (ms: number) => `${(ms - T0) / MIN}m`;
    const on = discussionView(d({ turns_used: 12 }), T0)!;
    expect(discussionLabel(on, clock)).toEqual({ full: "Discussion until 30m · 12/60 turns · ends 15m unless you write", short: "Until 30m · 12/60 turns" });
    expect(discussionLabel(discussionView(d({ untilMin: 10, awayMin: 15 }), T0)!, clock)).toEqual({ full: "Discussion until 10m · 0/60 turns", short: "Until 10m · 0/60 turns" });
    const short: Record<string, string> = { time: "time up", away: "you were away", turns: "60 turns", off: "turned off", paused: "room paused", closed: "room closed" };
    for (const [reason, w] of Object.entries(short)) expect(discussionLabel(discussionView(d({ ended_reason: reason }), T0)!)).toEqual({ full: `Discussion ended: ${w}`, short: `Ended: ${w}` });
    expect(discussionLabel(discussionView(d({ ended_reason: "eclipse" }), T0)!)).toEqual({ full: "Discussion ended", short: "Ended" });
    // What a phone shows is a part of the control's name (the name is the wide text), so speech input still finds it.
    for (const v of [on, discussionView(d({ ended_reason: "away" }), T0)!]) {
      const { full, short } = discussionLabel(v, clock);
      expect(full.toLowerCase()).toContain(short.toLowerCase());
    }
  });
  it("the next instant it ends by itself: the earlier of until and away_at, none once ended", () => {
    expect(discussionNextEnd(d({ untilMin: 30, awayMin: 15 }), T0)).toBe(T0 + 15 * MIN);
    expect(discussionNextEnd(d({ untilMin: 10, awayMin: 15 }), T0)).toBe(T0 + 10 * MIN);
    expect(discussionNextEnd(d({ awayMin: 15 }), T0 + 15 * MIN)).toBeUndefined();
    expect(discussionNextEnd(d({ ended_reason: "off" }), T0)).toBeUndefined();
    expect(discussionNextEnd(undefined, T0)).toBeUndefined();
  });
  it("offers a few lengths, none above the server's 120 minutes", () => {
    expect(DISCUSSION_MINUTES).toEqual([5, 10, 15, 30, 60, 90, 120]);
    expect(DEFAULT_DISCUSSION_MINUTES).toBe(30);
    expect(DISCUSSION_MINUTES).toContain(DEFAULT_DISCUSSION_MINUTES);
  });
});
