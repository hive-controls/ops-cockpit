// The rooms view's rules (UI spec section 7, rooms design 5): how a state
// becomes a word, how rooms and seats sort, what a turn line says, what a
// message will start, and the commands shown beside the controls. Pure
// functions; the components only render what they return.
import {
  AllMention,
  DiscussionEndedAway,
  DiscussionEndedClosed,
  DiscussionEndedOff,
  DiscussionEndedPaused,
  DiscussionEndedTime,
  DiscussionEndedTurns,
  HereMention,
  PromptAsk,
  PromptBudget,
  PromptFailed,
  RoomMaxMentions,
  RoomMaxTextBytes,
  RoomMaxTurnBudget,
  RoomDiscussionAwayMinutes,
  RoomMaxDiscussionMinutes,
  RoomMaxDiscussionTurns,
  StartFailed,
  StartStarted,
  StartStarting,
  StartWaiting,
  type InviteSpec,
  type RoomInvite,
  RoomStateClosed,
  RoomStatePaused,
  RoomStateQuiet,
  RoomStateWaiting,
  RoomStateWorking,
  RoomStatusOpen,
  SeatDetailDaemonSilent,
  SeatDetailNotChecking,
  SeatStateEmpty,
  SeatStateIdle,
  SeatStateMuted,
  SeatStateUnreachable,
  SeatStateWaking,
  SeatStateWorking,
  TurnCancelled,
  TurnFailed,
  TurnQueued,
  TurnTriggerOwner,
  TurnReplied,
  TurnRunning,
  TurnSilent,
  TurnSkipped,
  WakeKindPoll,
  OwnerMention,
  type RoomDiscussion,
  type RoomPrompt,
  type RoomSummary,
  type RoomTurn,
  type SeatInfo,
} from "../generated/cockpitapi";
import type { GlyphName } from "../components/Icon";
import type { Tone } from "../components/Chip";
import { commandArg, commandText, operatorText } from "../lib/text";
import { parseMentions, typingMention } from "./mentions";

// ---- rooms -------------------------------------------------------------------

export type RoomStateKind = "waiting" | "working" | "quiet" | "paused" | "closed" | "open" | "unrecognised" | "not-reported";

export interface RoomStateView {
  kind: RoomStateKind;
  word: string;
  glyph: GlyphName;
  tone: Tone;
  /** The state as sent, for an unrecognised one. */
  raw?: string;
}

type KnownRoomState = Exclude<RoomStateKind, "unrecognised" | "not-reported">;

const ROOM_STATE: Record<KnownRoomState, Omit<RoomStateView, "kind">> = {
  waiting: { word: "Waiting on you", glyph: "warn", tone: "inert" },
  working: { word: "Working", glyph: "live", tone: "armed" },
  quiet: { word: "Quiet", glyph: "current", tone: "neutral" },
  paused: { word: "Paused", glyph: "paused", tone: "stale" },
  closed: { word: "Closed", glyph: "lock", tone: "absent" },
  // Only the stored lifecycle word of an older server: it says the room is open and nothing about whether anything waits.
  open: { word: "Open · state not reported", glyph: "not-reported", tone: "neutral" },
};

/**
 * A room's state, as a person reads it. A contract 1.5 server sends `state`; a client falls back to the stored
 * lifecycle `status` only for an older server (the contract's own words), and says "not reported" when neither came.
 */
export function roomStateView(r: Pick<RoomSummary, "state" | "status">): RoomStateView {
  const raw = r.state || r.status || "";
  if (!raw) return { kind: "not-reported", word: "State not reported", glyph: "not-reported", tone: "neutral" };
  const byState: Record<string, KnownRoomState> = {
    [RoomStateWaiting]: "waiting",
    [RoomStateWorking]: "working",
    [RoomStateQuiet]: "quiet",
    [RoomStatePaused]: "paused",
    [RoomStateClosed]: "closed",
    // "paused" and "closed" are both a derived state and a stored lifecycle word, so one entry covers each; "open" is
    // only a lifecycle, the word an older server may send alone: it does not say that nothing waits, so it is not "Quiet".
    [RoomStatusOpen]: "open",
  };
  const kind = byState[raw];
  if (!kind) return { kind: "unrecognised", word: "Unrecognized state", glyph: "info", tone: "neutral", raw };
  return { kind, ...ROOM_STATE[kind] };
}

/**
 * Whether a room's lists and counts can be trusted to be complete. A server of contract 1.5 or later always sends a
 * room's `state` and `status`, and it leaves out what is empty or zero (no `prompts`, no `members`, no `member_count`),
 * so there an omitted list is empty. A server that sends neither is older: an omitted list says nothing, and the screen
 * must not read it as empty. This is the one place that tells the two apart.
 */
export const omitsWhatIsEmpty = (room: Pick<RoomSummary, "state" | "status"> | undefined): boolean => !!room?.state && !!room.status;

const ROOM_RANK: Record<RoomStateKind, number> = { waiting: 0, working: 1, quiet: 2, open: 2.5, paused: 3, closed: 4, unrecognised: 5, "not-reported": 5 };

export interface RoomGroup {
  kind: RoomStateKind;
  title: string;
  rooms: RoomSummary[];
}

const GROUP_TITLE: Record<RoomStateKind, string> = {
  waiting: "Waiting on you",
  working: "Working",
  quiet: "Quiet",
  paused: "Paused",
  closed: "Closed",
  open: "Open",
  unrecognised: "Other",
  "not-reported": "Other",
};

/** Waiting rooms first, then working, quiet, paused; by name inside a group. Empty groups are left out. */
export function groupRooms(rooms: readonly RoomSummary[]): RoomGroup[] {
  const groups = new Map<number, RoomGroup>();
  for (const r of rooms) {
    const kind = roomStateView(r).kind;
    const rank = ROOM_RANK[kind];
    let g = groups.get(rank);
    if (!g) groups.set(rank, (g = { kind, title: GROUP_TITLE[kind], rooms: [] }));
    g.rooms.push(r);
  }
  const name = (r: RoomSummary) => (r.name || r.id).toLowerCase();
  return [...groups.entries()].sort((a, b) => a[0] - b[0]).map(([, g]) => ({ ...g, rooms: g.rooms.sort((a, b) => name(a).localeCompare(name(b)) || a.id.localeCompare(b.id)) }));
}

/** The reason a room waits, in the server's words, or what the state itself means when it sent none. */
export function waitingReason(r: Pick<RoomSummary, "waiting_reason">): string | undefined {
  const t = (r.waiting_reason ?? "").trim();
  return t || undefined;
}

// ---- seats -------------------------------------------------------------------

export type SeatStateKind = "working" | "waking" | "unreachable" | "idle" | "empty" | "muted" | "unrecognised" | "not-reported";

export interface SeatStateView {
  kind: SeatStateKind;
  word: string;
  glyph: GlyphName;
  tone: Tone;
  /** What the word means, in plain words. */
  meaning: string;
  raw?: string;
}

type KnownSeatState = Exclude<SeatStateKind, "unrecognised" | "not-reported">;

const SEAT_STATE: Record<KnownSeatState, Omit<SeatStateView, "kind">> = {
  working: { word: "Working", glyph: "live", tone: "armed", meaning: "It is taking a turn in this room now." },
  waking: { word: "Waking", glyph: "connecting", tone: "inert", meaning: "A turn is waiting for its session to pick it up." },
  unreachable: { word: "Unreachable", glyph: "offline", tone: "danger", meaning: "Its latest turn failed and you have not dismissed it." },
  idle: { word: "Idle", glyph: "current", tone: "neutral", meaning: "It has no turn in this room." },
  empty: { word: "No session", glyph: "skip", tone: "absent", meaning: "It has no session to wake." },
  muted: { word: "Muted", glyph: "paused", tone: "stale", meaning: "It keeps reading, cannot post, and a mention starts no turn." },
};

/** A seat's state in one room. A seat with no `state` (a server that omits it) is "not reported", never "Idle" (CR-7). */
export function seatStateView(s: Pick<SeatInfo, "state">): SeatStateView {
  if (!s.state) return { kind: "not-reported", word: "State not reported", glyph: "not-reported", tone: "neutral", meaning: "This server did not say what the seat is doing." };
  const known: Record<string, KnownSeatState> = {
    [SeatStateWorking]: "working",
    [SeatStateWaking]: "waking",
    [SeatStateUnreachable]: "unreachable",
    [SeatStateIdle]: "idle",
    [SeatStateEmpty]: "empty",
    [SeatStateMuted]: "muted",
  };
  const kind = known[s.state];
  if (!kind) return { kind: "unrecognised", word: "Unrecognized state", glyph: "info", tone: "neutral", meaning: "This app does not know that state.", raw: s.state };
  return { kind, ...SEAT_STATE[kind] };
}

const SEAT_RANK: Record<SeatStateKind, number> = { working: 0, waking: 1, unreachable: 2, idle: 3, empty: 4, muted: 5, unrecognised: 6, "not-reported": 6 };

/** Working, waking, unreachable, idle, empty, muted; by handle inside a state (D-g). */
export function sortSeats(seats: readonly SeatInfo[]): SeatInfo[] {
  return [...seats].sort((a, b) => SEAT_RANK[seatStateView(a).kind] - SEAT_RANK[seatStateView(b).kind] || a.handle.localeCompare(b.handle));
}

/** Plain words for a waking seat's `state_detail`; the server's own words for anything else. */
export function stateDetailWords(detail: string | undefined): string | undefined {
  if (!detail) return undefined;
  if (detail === SeatDetailDaemonSilent) return "Daemon not answering: the seat's machine has not checked in for 45 seconds.";
  if (detail === SeatDetailNotChecking) return "Not checking: this seat has not looked for turns for 45 seconds.";
  return detail;
}

/** Why Take a turn is unavailable for a seat, or undefined when it is available (rooms design 5.7). */
export function takeTurnBlock(s: Pick<SeatInfo, "state">, roomPaused: boolean): string | undefined {
  if (roomPaused) return "The room is paused";
  switch (s.state) {
    case SeatStateEmpty:
      return "No session on this seat";
    case SeatStateMuted:
      return "Muted";
    case SeatStateWorking:
    case SeatStateWaking:
      return "Already working";
    default:
      return undefined;
  }
}

// ---- turns ---------------------------------------------------------------------

export interface TurnLine {
  text: string;
  glyph: GlyphName;
  tone: Tone;
  /** The turn is over (it will not change again). */
  ended: boolean;
  failed: boolean;
}

/**
 * The one line a turn is in the transcript, updated in place as the turn moves
 * (rooms design 5.3). `wakeKind` is the seat's, to tell a queued turn that waits
 * for a daemon from one that waits for a session to look.
 */
export function turnLine(t: Pick<RoomTurn, "status" | "reason" | "seat" | "trigger">, wakeKind?: string): TurnLine {
  const who = t.seat ? `@${t.seat}` : "A seat";
  // A turn the owner forced says so (the contract carries the trigger on every turn).
  const asked = t.trigger === TurnTriggerOwner ? " (you asked)" : "";
  const why = operatorText(t.reason ?? "", 160).shown; // the machine's own text: no bidi or control characters
  switch (t.status) {
    case TurnQueued:
      return { text: (wakeKind === WakeKindPoll ? `Waiting for ${who} to check in` : `Waking ${who}`) + asked, glyph: "connecting", tone: "inert", ended: false, failed: false };
    case TurnRunning:
      return { text: `${who} is taking a turn${asked}`, glyph: "live", tone: "armed", ended: false, failed: false };
    case TurnReplied:
      return { text: `${who} took a turn${asked}`, glyph: "pass", tone: "live", ended: true, failed: false };
    case TurnSilent:
      return { text: why ? `${who}'s turn ended: ${why}` : `${who} read it and posted nothing${asked}`, glyph: "skip", tone: "neutral", ended: true, failed: false };
    case TurnSkipped:
      return { text: `${who} had already read this`, glyph: "skip", tone: "neutral", ended: true, failed: false };
    case TurnFailed:
      return { text: `${who} could not be reached${why ? `: ${why}` : ""}`, glyph: "error", tone: "danger", ended: true, failed: true };
    case TurnCancelled:
      return { text: why || `${who}'s turn was cancelled`, glyph: "skip", tone: "neutral", ended: true, failed: false };
    default:
      return { text: `${who}: turn state "${t.status}" is not one this app knows`, glyph: "info", tone: "neutral", ended: false, failed: false };
  }
}

// ---- prompts (what waits on the owner) -----------------------------------------

export interface PromptView {
  prompt: RoomPrompt;
  key: string;
  /** "@beta asks" — what the navigator announces after "Prompt 2 of 3:". */
  words: string;
  /** Where in the transcript it belongs (a seq), so the navigator reads top to bottom. */
  anchor: number;
}

/**
 * The room's prompts in transcript order: an ask sits at its message, a failed turn at its turn line, and the budget
 * notice last. `seqOfTurn` finds the message that carries a turn line, when it is loaded.
 */
export function promptViews(prompts: readonly RoomPrompt[] | undefined, seqOfTurn: (turnId: number) => number | undefined): PromptView[] {
  const out: PromptView[] = [];
  for (const p of prompts ?? []) {
    const seat = p.seat ? `@${p.seat}` : "A seat";
    if (p.kind === PromptAsk) out.push({ prompt: p, key: `ask-${p.seq ?? 0}`, words: `${seat} asks`, anchor: p.seq ?? Number.MAX_SAFE_INTEGER - 2 });
    else if (p.kind === PromptFailed) out.push({ prompt: p, key: `failed-${p.turn_id ?? 0}`, words: `${seat} could not be reached`, anchor: (p.turn_id && seqOfTurn(p.turn_id)) || Number.MAX_SAFE_INTEGER - 1 });
    else if (p.kind === PromptBudget) out.push({ prompt: p, key: `budget-${p.seat ?? ""}`, words: `${seat} was not woken: seat turns are spent`, anchor: Number.MAX_SAFE_INTEGER });
  }
  return out.sort((a, b) => a.anchor - b.anchor || a.key.localeCompare(b.key));
}

/** "2 prompts waiting for your review" (D-b). A count of decisions, not of unread messages. */
export function promptsWords(n: number): string {
  return n === 0 ? "Nothing waits on you" : n === 1 ? "1 prompt waiting for your review" : `${n} prompts waiting for your review`;
}

// ---- the composer ---------------------------------------------------------------

const encoder = new TextEncoder();
/** The size of a message as the server counts it: decoded UTF-8 bytes. */
export const utf8Bytes = (s: string): number => encoder.encode(s).length;
export const MESSAGE_LIMIT_BYTES = RoomMaxTextBytes;
/** True when the text is over the limit; exactly at the limit is accepted (cockpitapi limits). */
export const overMessageLimit = (s: string): boolean => utf8Bytes(s) > MESSAGE_LIMIT_BYTES;

export const formatKiB = (bytes: number): string => `${(bytes / 1024).toFixed(1)} KiB`;

export interface EffectView {
  /** One sentence, always present. */
  text: string;
  /** The seats that will take a turn, for the test and the announcement. */
  starts: string[];
}

export interface EffectInput {
  text: string;
  members: readonly SeatInfo[];
  budget: number | undefined;
  used: number | undefined;
  paused: boolean;
  /** The server offers the owner's `@all` (rooms.all). Off, `@all` is a name like any other, as before contract 1.8. */
  all?: boolean;
  /** The server offers shown names (rooms.alias): a mention of a member's shown name says which handle to write. */
  alias?: boolean;
  /** A discussion is on in the room now (rooms.discussion): every message gives every other member a turn. */
  discussion?: boolean;
}

const seatWords = (s: SeatInfo): string => `@${s.handle}${s.model ? ` (${operatorText(s.model, 30).shown})` : ""}`;
const joinWords = (xs: string[]): string => (xs.length <= 1 ? (xs[0] ?? "") : `${xs.slice(0, -1).join(", ")} and ${xs[xs.length - 1]}`);
const seatsWord = (n: number): string => (n === 1 ? "1 seat" : `${n} seats`);
/** A member a turn can reach: not muted and with a session (internal/rooms planAll, decideMention). A state not reported is not judged. */
const reachable = (s: SeatInfo): boolean => s.state !== SeatStateMuted && s.state !== SeatStateEmpty;
/** A member that already has a turn waiting or running: a new message folds into it and starts nothing new. */
const hasTurn = (s: SeatInfo): boolean => s.state === SeatStateWorking || s.state === SeatStateWaking;

/**
 * What sending the message will do, said before it is sent (D-f, CR-4): which seats take a turn and with which
 * model, which mentions start nothing and why, and what the owner's message does to the seat-turn budget (it resets
 * the count, rooms design 4.1). No mention at all: "No seat will take a turn." With `@all` (rooms.all) the count of
 * seats it wakes comes first, then the members it cannot wake; in a discussion (rooms.discussion) it says only how many
 * seats get a turn (two lines at most on a phone: the discussion's dialog says the rest, the budget line included).
 */
export function effectLine(i: EffectInput): EffectView {
  const byHandle = new Map(i.members.map((m) => [m.handle.toLowerCase(), m]));
  const byAlias = new Map(i.alias ? i.members.filter((m) => m.alias).map((m) => [m.alias!.toLowerCase(), m]) : []);
  let handles = parseMentions(i.text).filter((h) => h !== OwnerMention);
  // A handle still being typed at the very end of the box ("@alp|") is not yet a mention of anyone: it is not
  // reported as a seat that is not in the room until the writer has moved on from it.
  // `@all` and a shown name are whole words too: a message sent right after typing one does what the preview says.
  const typing = typingMention(i.text)?.query;
  const whole = (t: string) => byHandle.has(t) || byAlias.has(t) || (!!i.all && (t === AllMention || t === HereMention));
  if (typing !== undefined && !whole(typing)) handles = handles.filter((h) => h !== typing);
  // The owner's @all (or @here) is not a seat: it is neither a mention that counts against the limit nor an unknown name.
  // The word the owner typed is the word the preview uses; both in one text read "@all".
  const everyoneWord = !i.all ? undefined : handles.includes(AllMention) ? AllMention : handles.includes(HereMention) ? HereMention : undefined;
  const everyone = everyoneWord !== undefined;
  if (i.all) handles = handles.filter((h) => h !== AllMention && h !== HereMention);
  const acting = handles.slice(0, RoomMaxMentions);
  const reached = everyone ? i.members.filter(reachable) : [];
  const starts: SeatInfo[] = [];
  // A note that starts with a name (a handle or a shown name) keeps that name as written: only the other notes get a capital.
  const notes: { text: string; named?: boolean }[] = [];
  for (const h of acting) {
    const seat = byHandle.get(h);
    const shown = seat ? undefined : byAlias.get(h);
    if (shown) notes.push({ text: `${h} is the shown name of @${shown.handle}: write @${shown.handle} to wake it`, named: true });
    else if (!seat) notes.push({ text: `@${h} is not in this room`, named: true });
    else if (everyone) continue; // @all names it already: reached, or among those it cannot wake
    else if (seat.state === SeatStateMuted) notes.push({ text: `@${seat.handle} is muted`, named: true });
    else if (seat.state === SeatStateEmpty) notes.push({ text: `@${seat.handle} has no session to wake`, named: true });
    else if (hasTurn(seat)) notes.push({ text: `@${seat.handle} already has a turn waiting`, named: true });
    else starts.push(seat);
  }
  if (handles.length > RoomMaxMentions) notes.push({ text: `only the first ${RoomMaxMentions} mentions count` });
  const parts: string[] = [];
  if (i.paused) parts.push("The room is paused: your message is recorded and no seat takes a turn.");
  else if (everyone) {
    // One click can wake up to 49 sessions: the count is the first thing said, in plain numbers.
    const waiting = reached.filter(hasTurn);
    const woken = reached.filter((s) => !hasTurn(s));
    starts.push(...woken);
    parts.push(`@${everyoneWord} wakes ${woken.length === 0 ? "no seat" : seatsWord(woken.length)}${waiting.length > 0 ? `; ${waiting.length} already ${waiting.length === 1 ? "has" : "have"} a turn waiting` : ""}.`);
    const cannot = i.members.filter((s) => !reachable(s)).map((s) => `@${s.handle} (${s.state === SeatStateMuted ? "muted" : "no session"})`);
    if (cannot.length > 0) parts.push(`Not woken: ${cannot.join(", ")}.`);
  } else if (i.discussion) {
    if (starts.length > 0) parts.push(`${joinWords(starts.map(seatWords))} ${starts.length === 1 ? "takes" : "take"} a turn.`);
    const named = new Set(acting);
    const others = i.members.filter((s) => reachable(s) && !hasTurn(s) && !named.has(s.handle.toLowerCase()));
    const one = others.length === 1;
    const who = starts.length > 0 ? `${one ? "1 other seat" : `${others.length} other seats`} also ${one ? "gets" : "get"}` : `${seatsWord(others.length)} ${one ? "gets" : "get"}`;
    parts.push(others.length === 0 ? `Discussion on: no${starts.length > 0 ? " other" : ""} seat gets a new turn.` : `Discussion on: ${who} a turn.`);
    starts.push(...others);
  } else if (starts.length === 0) parts.push("No seat will take a turn.");
  else parts.push(`${joinWords(starts.map(seatWords))} ${starts.length === 1 ? "takes" : "take"} a turn.`);
  if (notes[0]) {
    const text = notes.map((n) => n.text).join("; ");
    parts.push(`${notes[0].named ? text : text.replace(/^./, (c) => c.toUpperCase())}.`);
  }
  if (i.budget !== undefined && i.used !== undefined && !(i.discussion && !i.paused)) {
    parts.push(`Seat turns: ${Math.max(0, i.budget - i.used)} of ${i.budget} left now; sending sets them back to ${i.budget}.`);
  }
  return { text: parts.join(" "), starts: i.paused ? [] : starts.map((s) => s.handle) };
}

/** The current mention being typed at the caret (`@al|`), for suggestions; null when the caret is not in one. */
export function mentionAtCaret(text: string, caret: number): { start: number; query: string } | null {
  return typingMention(text.slice(0, caret));
}

/**
 * Members whose handle starts with what was typed after the "@", the owner's own word `@owner` never offered. With shown
 * names (`byAlias`), a member whose shown name starts with it is offered too: picking it writes the handle, the only
 * name that wakes the seat.
 */
export function suggestMentions(members: readonly SeatInfo[], query: string, limit = 6, byAlias = false): SeatInfo[] {
  const fits = (m: SeatInfo) => m.handle.toLowerCase().startsWith(query) || (byAlias && !!m.alias && m.alias.toLowerCase().startsWith(query));
  return members.filter((m) => fits(m) && m.handle.toLowerCase() !== OwnerMention).slice(0, limit);
}

// ---- shown names (contract 1.8, rooms.alias) ----------------------------------------------------

/**
 * How a seat is named on screen. With shown names offered and one set: the shown name, then the handle, which is the
 * only name that wakes it. Otherwise the handle alone, as before.
 */
export function seatName(s: Pick<SeatInfo, "handle" | "alias">, aliases: boolean): { shown?: string; handle: string } {
  const shown = aliases ? s.alias?.trim() : undefined;
  return shown ? { shown, handle: `@${s.handle}` } : { handle: `@${s.handle}` };
}

// ---- timed discussions (contract 1.8, rooms.discussion) -----------------------------------------

/** The lengths a discussion can be started or set to, in minutes: a few choices, none above the server's limit. */
export const DISCUSSION_MINUTES = [5, 10, 15, 30, 60, 90, 120].filter((m) => m <= RoomMaxDiscussionMinutes);
export const DEFAULT_DISCUSSION_MINUTES = 30;
export const DISCUSSION_MAX_TURNS = RoomMaxDiscussionTurns;
export const DISCUSSION_AWAY_MINUTES = RoomDiscussionAwayMinutes;
/** Why a discussion is limited, in one sentence for the owner. */
export const DISCUSSION_LIMIT_WORDS = `It is limited so that seats never talk for long without you: it also ends at ${RoomMaxDiscussionTurns} turns, or after ${RoomDiscussionAwayMinutes} minutes without a message from you here.`;

const END_WORDS: Record<string, string> = {
  [DiscussionEndedTime]: "its time was up",
  [DiscussionEndedAway]: `you were away for ${RoomDiscussionAwayMinutes} minutes`,
  [DiscussionEndedTurns]: `it reached ${RoomMaxDiscussionTurns} turns`,
  [DiscussionEndedOff]: "you turned it off",
  [DiscussionEndedPaused]: "the room was paused",
  [DiscussionEndedClosed]: "the room was closed",
};

export type DiscussionView =
  | {
      on: true;
      /** When it ends by its time, and when it ends unless the owner writes (absent when the server sent none). */
      until: number;
      awayAt: number | undefined;
      turnsUsed: number;
    }
  | {
      on: false;
      reason: string;
      /** "Discussion ended: you were away for 15 minutes." */
      words: string;
      turnsUsed: number;
      /** The end was worked out here from the clock: no write has stored it yet. */
      derived: boolean;
    };

/** "Discussion ended: <why>." for an end reason the server sent or this page worked out. */
export function discussionEndWords(reason: string): string {
  const why = END_WORDS[reason];
  return why ? `Discussion ended: ${why}.` : `Discussion ended. The server gave the reason "${operatorText(reason, 40).shown}", which this page does not know.`;
}

/**
 * A room's latest discussion as of `now` (server time), or undefined when it never had one (or the server's times
 * cannot be read). The server derives an end by time or absence when it is read, before any write stores it; so does
 * this, by the same rule (rooms_discussion.go): the end is the earlier of `until` and `away_at`, and at the same
 * instant it is the time. So the page says "ended" when the time comes, without a reload and without a request.
 */
export function discussionView(d: RoomDiscussion | undefined, now: number): DiscussionView | undefined {
  if (!d) return undefined;
  const turnsUsed = d.turns_used ?? 0;
  if (d.ended_reason) return { on: false, reason: d.ended_reason, words: discussionEndWords(d.ended_reason), turnsUsed, derived: false };
  const until = Date.parse(d.until);
  if (Number.isNaN(until)) return undefined;
  const away = d.away_at ? Date.parse(d.away_at) : NaN;
  const awayAt = Number.isNaN(away) ? undefined : away;
  const derive = (reason: string): DiscussionView => ({ on: false, reason, words: discussionEndWords(reason), turnsUsed, derived: true });
  if (turnsUsed >= RoomMaxDiscussionTurns) return derive(DiscussionEndedTurns);
  const end = awayAt === undefined ? until : Math.min(until, awayAt);
  if (now >= end) return derive(awayAt === undefined || until <= awayAt ? DiscussionEndedTime : DiscussionEndedAway);
  return { on: true, until, awayAt, turnsUsed };
}

/** True when a discussion is on in the room now. */
export const discussionOn = (d: RoomDiscussion | undefined, now: number): boolean => discussionView(d, now)?.on === true;

/** "14:20" in the reader's own time zone and clock style. */
export const clockWords = (ms: number): string => new Intl.DateTimeFormat(undefined, { hour: "2-digit", minute: "2-digit" }).format(ms);

/** The discussion dialog's sentences while one is on, times in the reader's local time. */
export function discussionOnWords(v: Extract<DiscussionView, { on: true }>, clock: (ms: number) => string = clockWords): { head: string; detail: string } {
  const away = v.awayAt !== undefined && v.awayAt < v.until ? ` It ends at ${clock(v.awayAt)} unless you write here.` : "";
  return {
    head: `Discussion on until ${clock(v.until)}.${away} ${v.turnsUsed} of ${RoomMaxDiscussionTurns} turns used.`,
    detail: `Every message reaches every seat, and a seat replies only when it adds something new. Its turns use no seat turns. Each message you send here counts as you being here for ${RoomDiscussionAwayMinutes} more minutes.`,
  };
}

const END_SHORT: Record<string, string> = {
  [DiscussionEndedTime]: "time up",
  [DiscussionEndedAway]: "you were away",
  [DiscussionEndedTurns]: `${RoomMaxDiscussionTurns} turns`,
  [DiscussionEndedOff]: "turned off",
  [DiscussionEndedPaused]: "room paused",
  [DiscussionEndedClosed]: "room closed",
};

/**
 * The discussion's one compact control, short enough for a phone's Send row. `full` is what a wide screen shows and the
 * control's accessible name: "Discussion until 11:00 PM · 3/60 turns · ends 10:45 PM unless you write", or "Discussion
 * ended: you were away". `short` is what a phone shows, a part of the name ("Until 11:00 PM · 3/60 turns", "Ended: you
 * were away": the line above says "Discussion on"); a phone cuts it short before it moves Send.
 */
export function discussionLabel(v: DiscussionView, clock: (ms: number) => string = clockWords): { full: string; short: string } {
  if (!v.on) {
    const why = END_SHORT[v.reason];
    return { full: why ? `Discussion ended: ${why}` : "Discussion ended", short: why ? `Ended: ${why}` : "Ended" };
  }
  const turns = `${v.turnsUsed}/${RoomMaxDiscussionTurns} turns`;
  const away = v.awayAt !== undefined && v.awayAt < v.until ? ` · ends ${clock(v.awayAt)} unless you write` : "";
  return { full: `Discussion until ${clock(v.until)} · ${turns}${away}`, short: `Until ${clock(v.until)} · ${turns}` };
}

/** The next instant at which a running discussion ends by itself (its time or the owner's absence), after `now`. */
export function discussionNextEnd(d: RoomDiscussion | undefined, now: number): number | undefined {
  const v = discussionView(d, now);
  if (!v?.on) return undefined;
  return v.awayAt === undefined ? v.until : Math.min(v.until, v.awayAt);
}

// ---- terminal commands ----------------------------------------------------------
// The command that does what a control does (the TerminalCommand rule: a value that is not command-safe becomes its
// placeholder, and what is copied is what is shown). The verbs and flags are the kit's `opskit room owner <verb>`; the
// copy of its table in ownerVerbs.json is what ownerCommand.test.ts holds every command here to.

export const ownerCommand = {
  // Every field the dialog sends is a flag: name and purpose are text a person wrote (quoted when that is exact in bash and
  // PowerShell and runs nothing else in cmd.exe, else a placeholder), each member a handle, the budget a number, --listed only when set.
  create: (c: { name?: string; purpose?: string; members?: readonly string[]; budget?: number; listed?: boolean }) =>
    `opskit room owner create --name ${commandText(c.name, "<name>")}${c.purpose ? ` --purpose ${commandText(c.purpose, "<purpose>")}` : ""}${(c.members ?? []).map((h) => ` --member ${commandArg(h, "<seat>")}`).join("")}${c.budget !== undefined && Number.isInteger(c.budget) ? ` --budget ${c.budget}` : ""}${c.listed ? " --listed" : ""}`,
  addMember: (room: string, seat: string | undefined) => `opskit room owner add-member --room ${commandArg(room, "<room>")} --seat ${commandArg(seat, "<seat>")}`,
  removeMember: (room: string, seat: string) => `opskit room owner remove-member --room ${commandArg(room, "<room>")} --seat ${commandArg(seat, "<seat>")}`,
  send: (room: string, text?: string) => `opskit room owner send --room ${commandArg(room, "<room>")} --text ${commandText(text, "<message>")}`,
  forceTurn: (room: string, seat: string) => `opskit room owner force-turn --room ${commandArg(room, "<room>")} --seat ${commandArg(seat, "<seat>")}`,
  /** `on` pauses; the kit resumes with --off. */
  pause: (room: string, on: boolean) => `opskit room owner pause --room ${commandArg(room, "<room>")}${on ? "" : " --off"}`,
  close: (room: string) => `opskit room owner close --room ${commandArg(room, "<room>")}`,
  mute: (room: string, seat: string, on: boolean) => `opskit room owner mute --room ${commandArg(room, "<room>")} --seat ${commandArg(seat, "<seat>")}${on ? "" : " --off"}`,
  deleteSeat: (seat: string) => `opskit room owner delete-seat --seat ${commandArg(seat, "<seat>")}`,
  setBudget: (room: string, budget: number | undefined) => `opskit room owner set-budget --room ${commandArg(room, "<room>")} --budget ${budget === undefined ? "<n>" : budget}`,
  dismissAsk: (room: string, seq: number) => `opskit room owner dismiss --room ${commandArg(room, "<room>")} --seq ${seq}`,
  dismissTurn: (room: string, turnId: number) => `opskit room owner dismiss --room ${commandArg(room, "<room>")} --turn ${turnId}`,
  confirmRequest: (request: string) => `opskit room owner confirm-request --request ${commandArg(request, "<request>")}`,
  /** No machine: the kit's default (the machine the command runs on); an empty or unsafe one copies as a placeholder. */
  invite: (room: string, i: { seat?: string; machine?: string; repo?: string; brief?: string }) =>
    `opskit room owner invite --room ${commandArg(room, "<room>")} --seat ${commandArg(i.seat, "<seat>")}${i.machine === undefined ? "" : ` --machine ${commandArg(i.machine, "<machine>")}`}${i.repo ? ` --repo ${commandArg(i.repo, "<repo>")}` : ""}${i.brief ? ` --brief ${commandText(i.brief, "<task>")}` : ""}`,
  showInvite: (invite: string) => `opskit room owner show-invite --invite ${commandArg(invite, "<invite>")}`,
  revokeInvite: (invite: string) => `opskit room owner revoke-invite --invite ${commandArg(invite, "<invite>")}`,
  /** No seat: the owner takes the lead. */
  setLead: (room: string, seat?: string) => `opskit room owner set-lead --room ${commandArg(room, "<room>")}${seat ? ` --seat ${commandArg(seat, "<seat>")}` : ""}`,
  /** The kit ends a discussion only (--minutes 0); one starts or changes in the browser. */
  endDiscussion: (room: string) => `opskit room owner discuss --room ${commandArg(room, "<room>")} --minutes 0`,
  /** No alias: the kit clears the shown name. */
  setAlias: (seat: string, alias?: string) => `opskit room owner set-alias --seat ${commandArg(seat, "<seat>")}${alias ? ` --alias ${commandArg(alias, "<name>")}` : ""}`,
  denyRequest: (request: string, reason?: string) => `opskit room owner deny-request --request ${commandArg(request, "<request>")}${reason ? ` --reason ${commandText(reason, "<reason>")}` : ""}`,
} as const;

// ---- invites and the lead (contract 1.7, rooms.invites) ---------------------------------

/** A server without rooms.invites may refuse more seat turns than this (cockpitapi limits.go). */
export const LEGACY_TURN_LIMIT = 10;
export const turnLimit = (invites: boolean): number => (invites ? RoomMaxTurnBudget : LEGACY_TURN_LIMIT);

/**
 * The one line an invited session needs. The kit builds the same words (its start line); the code is opaque text from
 * the server, used here and copied, never kept.
 */
export const startLine = (room: string, seat: string, code: string): string => `Join room ${room} as @${seat}: call room_manage(action="accept", code="${code}") and follow its NEXT line.`;

/** Who starts an invited session, in words for the approval and the invite row. */
export function starterWords(i: Pick<InviteSpec, "auto_start" | "machine_id" | "provider" | "model">): string {
  if (!i.auto_start) return "You or the lead start it with its start line.";
  const how = [i.provider, i.model].filter(Boolean).join(" ");
  // Without a provider and a model T3 picks its own: the owner learns that before approving.
  return `opskit on ${i.machine_id || "its machine"} will start this agent${how ? ` (${how})` : " with T3's default model"}.`;
}

/** A daemon start's state in words (RoomInvite.start); the reason of a failure is the server's. */
export function startStateWords(i: Pick<RoomInvite, "start" | "reason">): string | undefined {
  switch (i.start) {
    case StartWaiting:
      return "Waiting for its machine to start it.";
    case StartStarting:
      return "Its machine is starting it.";
    case StartStarted:
      return "Started by its machine.";
    case StartFailed:
      return `The start failed${i.reason ? `: ${operatorText(i.reason, 160).shown}` : ""}. The start line still works.`;
    default:
      return i.start ? `Start state "${i.start}" is not one this app knows.` : undefined;
  }
}

export const readCommand = (room: string): string => `opskit room read ${commandArg(room, "<room>")}`;
export const listCommand = "opskit room list";

// ---- addresses --------------------------------------------------------------------

export const roomsHref = "/rooms";
export interface RoomsParams {
  /** Only messages to or from the owner. */
  ownerOnly: boolean;
  /** Leave the turn lines out. */
  hideTurns: boolean;
  /** Only this seat's messages (and what it was asked). */
  seat: string;
  /** The seats panel is open (a tab on a phone, a slide-over on a tablet; always shown on a wide screen). */
  seats: boolean;
}
export const DEFAULT_VIEW: RoomsParams = { ownerOnly: false, hideTurns: false, seat: "", seats: false };

export function parseRoomsParams(search: string): RoomsParams {
  const p = new URLSearchParams(search);
  const seat = (p.get("seat") ?? "").trim().toLowerCase();
  return { ownerOnly: p.get("only") === "owner", hideTurns: p.get("turns") === "hide", seat: /^[a-z0-9][a-z0-9-]{0,39}$/.test(seat) ? seat : "", seats: p.get("seats") === "1" };
}

export function roomsSearchString(v: RoomsParams): string {
  const s = new URLSearchParams();
  if (v.ownerOnly) s.set("only", "owner");
  if (v.hideTurns) s.set("turns", "hide");
  if (v.seat) s.set("seat", v.seat);
  if (v.seats) s.set("seats", "1");
  const t = s.toString();
  return t ? `?${t}` : "";
}

export const roomHref = (id: string, v: RoomsParams = DEFAULT_VIEW): string => `/rooms/${encodeURIComponent(id)}${roomsSearchString(v)}`;
export const viewIsDefault = (v: RoomsParams): boolean => !v.ownerOnly && !v.hideTurns && !v.seat;
