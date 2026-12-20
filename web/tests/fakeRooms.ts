// A small fake rooms server for component and browser tests. It answers as the real server was seen to answer:
// e2e/rooms-real.spec.ts runs one script (tests/roomsScenario.ts) against the real server and against this, and fails on
// any difference in status, fields or states, so a difference is a bug here. That script covers the GETs, every owner
// action, a seat's `take`, `post` and `request`, a t3 seat's relay (`claim`, `done`), and invites (a seat's `invites` and
// `accept`, a daemon start handed out in a claim and its `started` result). What the script does not reach
// (the daemon's 45 s silence, a running turn that expires, poll seats reading) is not modelled here. Contract 1.8 is here
// only as far as the screens' tests need it, each part behind its flag (off in the scenario): shown names (set_alias and the
// seats' alias) and a room's discussion (discuss, its start/change/end lines, the end derived on read, pause and close
// ending it, a browser send moving the away time). It queues no discussion turns and has no @all. All names are invented.
import { createHash } from "node:crypto";
import type { InviteSpec, RoomDetailResponse, RoomDiscussion, RoomInvite, RoomMessageRecord, RoomMessagesResponse, RoomOwnerRequest, RoomOwnerResponse, RoomPrompt, RoomRequestSummary, RoomSummary, RoomTurn, SeatInfo } from "../src/generated/cockpitapi";
import { parseMentions } from "../src/rooms/mentions";
import { FIXTURE_MARKER, NOW, ago, minutes } from "./fixtures";

/** A queued turn requested 20 minutes ago or more (the limit of a running turn) holds no ask to the lead (contract 1.7 rule 3). */
const stale = (t: RoomTurn): boolean => NOW - Date.parse(t.requested_at ?? "") >= minutes(20);

export interface FakeSeat {
  handle: string;
  model?: string;
  runtime?: string;
  repo?: string;
  machine_id?: string;
  wake_kind?: "t3" | "poll";
  hasSession?: boolean;
  muted?: boolean;
  doing?: string;
  doing_at?: string;
  busy_until?: string;
  state_detail?: string;
  wake_address?: string;
  /** The session key a poll seat was taken with (TakeSeatRequest.session_id): one session holds one seat per machine. */
  session_id?: string;
  /** The seat's machine claims (a t3 seat) or the seat reads and waits (a poll seat): a waking seat then has no detail. */
  alive?: boolean;
  /** The name others see (contract 1.8), sent only when the fake offers shown names. */
  alias?: string;
}

/** A room's latest discussion (contract 1.8), as the server stores it: epoch ms, and the stored end reason. */
export interface FakeDiscussion {
  until: number;
  away: number;
  turns: number;
  ended?: string;
}

export interface FakeRoom {
  id: string;
  name: string;
  purpose?: string;
  status: "open" | "paused" | "closed";
  budget: number;
  used: number;
  /** Offered to join requests. */
  listed?: boolean;
  members: string[];
  messages: RoomMessageRecord[];
  turns: RoomTurn[];
  brief?: RoomDetailResponse["brief"];
  /** The asks of the room by seq, and their state: stored, as the server stores them (rooms_asks), not worked out on a read. */
  asks: Map<number, "open" | "answered" | "dismissed">;
  dismissedTurns: Set<number>;
  budgetBlocked?: string;
  removed: Set<string>;
  /** The seats muted in this room: a mute belongs to the seat's place in one room. */
  muted: Set<string>;
  /** The room's lead (contract 1.7); none when the owner leads. */
  lead?: string;
  /** What a seat said it is doing in this room (a post's `doing`): the server keeps it per room. */
  doing: Map<string, { doing: string; at: string }>;
  discussion?: FakeDiscussion;
}

export interface Reply {
  status?: number;
  json?: unknown;
  headers?: Record<string, string>;
}

/** The server's id for a name: lower case, runs of anything else become one dash. */
const slug = (name: string) => name.toLowerCase().replace(/[^a-z0-9]+/g, "-").replace(/^-+|-+$/g, "");
/** The id the server makes for a name (owner.go roomIDFor): its Latin letters and digits, or a hash of the name when it has fewer than two. */
const roomIdFor = (name: string) => {
  const id = slug(name).slice(0, 40).replace(/-+$/, "");
  return id.length >= 2 ? id : `room-${createHash("sha256").update(name.trim().toLowerCase()).digest("hex").slice(0, 8)}`;
};
const BIDI = /[\u202A-\u202E\u2066-\u2069\u200E\u200F\u061C]/u;
/** model.go textOK: no control character (a line also no newline or tab), and, except in a message body, no direction character. */
const textRefusal = (field: string, s: string | undefined, kind: "line" | "note" | "body"): Reply | undefined => {
  for (const ch of s ?? "") {
    const bad = ch === "\n" || ch === "\t" ? kind === "line" : /\p{Cc}/u.test(ch) || (kind !== "body" && BIDI.test(ch));
    if (bad) return err(400, `${field} must be plain text without control or direction characters`);
  }
  return undefined;
};
interface TakeBody { handle?: string; repo: string; machine_id: string; runtime: string; session_id?: string; wake_kind?: "t3" | "poll"; wake_address?: string }
interface PostBody { room: string; seat: string; id: string; text: string; doing?: string; forward?: number }
/** An invite as the fake keeps it: the server's RoomInvite with its code, which leaves only where the contract allows. */
type FakeInvite = RoomInvite & { code: string; request?: string; reported?: boolean };
/** cockpitapi.RelayStart (the page never reads it, so it is not generated): a daemon start handed out in a claim. */
interface FakeStart { invite: string; room: string; seat: string; code: string; repo: string; provider?: string; model?: string }
const SAFE_ID = /^[A-Za-z0-9._:@+~-]{1,128}$/;
const RESERVED = ["owner", "all", "here", "you"];
const NO_CODE = "ask whoever invited this session for the line again: a code works once, on its own machine, for 24 hours";
/** An invite as a reply shows it: never the request it came from, the code only where the contract allows. */
const publicInvite = (i: FakeInvite, withCode: boolean): RoomInvite => {
  const o: Partial<FakeInvite> = { ...i };
  delete o.request;
  delete o.reported;
  if (!withCode) delete o.code;
  if (i.status !== "open") delete o.expires_at; // the server reports it only while the invite is open
  return o as RoomInvite;
};
const err = (status: number, error: string, hint = ""): Reply => ({ status, json: { error, hint } });
/** The server's invite ids and codes (invites.go): "iv-" and 16 base32 letters; the code is the id, a dot and 26 more. Here they are made from a counter, so a test run is the same each time. */
const base32 = (seed: string, n: number) => [...createHash("sha256").update(seed).digest()].slice(0, n).map((b) => "abcdefghijklmnopqrstuvwxyz234567"[b % 32]).join("");
/** The id of the nth invite a fake makes (1, 2, ...): tests find an invite by it. */
export const fakeInviteId = (n: number) => `iv-${base32(`invite ${n}`, 16)}`;

export class FakeRooms {
  rooms = new Map<string, FakeRoom>();
  seats = new Map<string, FakeSeat>();
  requests: RoomRequestSummary[] = [];
  /** What the fake saw: "METHOD /path" of every request, for tests that assert what a page called. */
  log: string[] = [];
  /** Which owner actions answer 403 (a session that may not write) or a fixed refusal. */
  refuse = new Map<string, Reply>();
  /** Called after every committed change, with the room id: tests turn it into a `rooms` wake. */
  onChange: (room: string | undefined) => void = () => {};
  /** Hold every GET until released, to test loading states and Pending. */
  gate: Promise<void> | null = null;
  /** A server that sends no seat or room state (CR-7). */
  omitState = false;
  /** A contract 1.7 server (rooms.invites): invites, the lead, seat turns up to 30. Off, the fake is a 1.6 server. */
  invitesOffered = false;
  invites: FakeInvite[] = [];
  /** Contract 1.8: shown names (rooms.alias) and timed discussions (rooms.discussion). Off, the fake is a 1.7 server. */
  aliasOffered = false;
  discussionOffered = false;
  /** The machines whose daemon allows starts, with the repos it lists (the latest claim's start_sessions and repos). */
  startMachines = new Map<string, string[]>();
  private nextInvite = 1;
  private nextTurn = 1;
  private nextRequest = 1;
  /** The last seq of the room when a turn started: what the seat posts after it decides `replied` or `silent`. */
  private startSeq = new Map<number, number>();
  private sent = new Map<string, { text: string; seq: number }>();

  // ---- building a world -------------------------------------------------------------------------------------------
  seat(s: FakeSeat): this {
    this.seats.set(s.handle, { hasSession: true, ...s });
    return this;
  }

  room(id: string, name: string, members: string[], o: Partial<FakeRoom> = {}): FakeRoom {
    const r: FakeRoom = { id, name, status: "open", budget: 6, used: 0, members: [...members], messages: [], turns: [], asks: new Map(), dismissedTurns: new Set(), removed: new Set(), muted: new Set(members.filter((h) => this.seats.get(h)?.muted)), doing: new Map(), ...o };
    this.rooms.set(id, r);
    return r;
  }

  /** Appends a message and returns it. `ago` is how long before the fixture clock it was written. */
  say(room: string, author: string, text: string, o: Partial<RoomMessageRecord> & { agoMs?: number } = {}): RoomMessageRecord {
    const r = this.must(room);
    const seq = (r.messages[r.messages.length - 1]?.seq ?? 0) + 1;
    const { agoMs = minutes(1), ...rest } = o;
    const kind = o.kind ?? (author === "owner" ? "owner" : "seat");
    const asked = parseMentions(text);
    // The server keeps a mention only of someone who can be mentioned: a seat of the room, or the owner.
    const mentions = o.mentions ?? (o.kind === "system" ? [] : asked).filter((h, i) => asked.indexOf(h) === i && (h === "owner" || this.rooms.get(room)?.members.includes(h)));
    const seat = this.seats.get(author);
    // A room with a lead: a seat's @owner goes to the lead, except the lead's own and one posted during a turn the owner caused.
    const askTo = kind === "seat" && r.lead && author !== r.lead && !o.forward && mentions.includes("owner") && !this.ownerCaused(r, author ?? "") && this.leadCanAnswer(r) ? { ask_to: r.lead } : {};
    const m: RoomMessageRecord = { seq, author, body: text, at: ago(agoMs), kind, ...(mentions.length > 0 ? { mentions } : {}), ...(seat?.model && kind === "seat" ? { model: seat.model } : {}), ...askTo, ...rest };
    // Who answers (rule 5): the owner's message answers the open asks of the seats it mentions. The lead's answers only
    // those with it now and with no open forward; never one that is the owner's, nor a forward; its forward answers nothing.
    const targets = mentions.filter((h) => h !== "owner" && h !== author);
    const byLead = kind === "seat" && !!r.lead && author === r.lead && !m.forward;
    const answers = (q: number) => {
      const x = r.messages.find((y) => y.seq === q);
      return !!x && targets.includes(x.author ?? "") && (kind === "owner" || (x.ask_to === author && !x.forward && !this.openForward(r, q)));
    };
    this.lastAnswered = kind === "owner" || byLead ? this.endAsks(r, [...r.asks].filter(([q, st]) => st === "open" && answers(q)).map(([q]) => q), "answered") : [];
    r.messages.push(m);
    if (kind === "seat" && (mentions.includes("owner") || m.forward)) r.asks.set(seq, "open");
    return m;
  }

  /** A turn of a seat in a room, with the system line that names it. Returns the turn. */
  turn(room: string, seat: string, status: string, o: Partial<RoomTurn> = {}): RoomTurn {
    const r = this.must(room);
    const t: RoomTurn = { id: this.nextTurn++, room, seat, trigger: "mention", status, requested_at: ago(minutes(2)), ...o };
    r.turns.push(t);
    this.say(room, "", `Waking @${seat}`, { kind: "system", turn_id: t.id, author: undefined });
    return t;
  }

  setTurn(id: number, status: string, o: Partial<RoomTurn> = {}): void {
    for (const r of this.rooms.values()) {
      const t = r.turns.find((x) => x.id === id);
      if (t) Object.assign(t, { status, ...(status === "running" ? { started_at: ago(0) } : {}), ...(["replied", "silent", "failed"].includes(status) ? { ended_at: ago(0) } : {}), ...o });
    }
  }

  /** n messages from the owner and the seats of a room, oldest first, one a minute. */
  bulk(room: string, n: number, text = (i: number) => `message number ${i}`): void {
    const r = this.must(room);
    const authors = ["owner", ...r.members];
    for (let i = 1; i <= n; i++) this.say(room, authors[i % authors.length]!, text(i), { agoMs: minutes(n - i + 10) });
  }

  private must(id: string): FakeRoom {
    const r = this.rooms.get(id);
    if (!r) throw new Error(`no fake room ${id}`);
    return r;
  }

  // ---- what the server derives ----------------------------------------------------------------------------------------
  /** The asks the last message answered (say), for the owner's send: the seats whose forwarded asks ended get a turn. */
  private lastAnswered: RoomMessageRecord[] = [];

  /** An ask's state; none for a message that is not an ask. */
  private askState(r: FakeRoom, m: RoomMessageRecord): string | undefined {
    return r.asks.get(m.seq);
  }

  /** An open forward of the ask, if one waits. */
  private openForward(r: FakeRoom, seq: number): RoomMessageRecord | undefined {
    return r.messages.find((f) => f.forward === seq && r.asks.get(f.seq) === "open");
  }

  /** Ends the open asks seqs, and with each the ask it forwards and the forwards of it: they end together (invites.go endAsks). */
  private endAsks(r: FakeRoom, seqs: number[], state: "answered" | "dismissed"): RoomMessageRecord[] {
    const out: RoomMessageRecord[] = [];
    const todo = [...seqs];
    while (todo.length > 0) {
      const q = todo.shift()!;
      if (r.asks.get(q) !== "open") continue;
      r.asks.set(q, state);
      const m = r.messages.find((x) => x.seq === q)!;
      out.push(m);
      if (m.forward) todo.push(m.forward);
      todo.push(...r.messages.filter((f) => f.forward === q && r.asks.get(f.seq) === "open").map((f) => f.seq));
    }
    return out;
  }

  /** Where the open asks to a lead go (rules A to C): to the owner once the seat is not the lead, is muted, or no turn runs in the room and none was queued there less than 20 minutes ago (by the fixtures' clock); an ask with an open forward stays (invites.go withLead, settleAsks). */
  private settleAsks(r: FakeRoom): void {
    const busy = r.turns.some((t) => t.status === "running" || (t.status === "queued" && !stale(t)));
    for (const m of r.messages) {
      if (!m.ask_to || r.asks.get(m.seq) !== "open" || this.openForward(r, m.seq)) continue;
      if (m.ask_to !== r.lead || r.muted.has(m.ask_to) || !busy) delete m.ask_to;
    }
  }

  /** A live turn of the seat that the owner caused: forced, or started by an owner's message (invites.go ownerCaused). */
  private ownerCaused(r: FakeRoom, seat: string): boolean {
    return r.turns.some((t) => t.seat === seat && (t.status === "queued" || t.status === "running") && (t.trigger === "owner" || r.messages.find((m) => m.seq === t.trigger_seq)?.kind === "owner"));
  }

  /** The lead can take an ask now: a member with a session, not muted, not unreachable, and a turn can be queued or joined (invites.go leadCanAnswer). */
  private leadCanAnswer(r: FakeRoom): boolean {
    const lead = r.lead;
    const s = lead ? this.seats.get(lead) : undefined;
    if (!lead || !s || !r.members.includes(lead) || r.muted.has(lead) || s.hasSession === false || r.status !== "open") return false;
    const mine = r.turns.filter((t) => t.seat === lead);
    const queued = mine.some((t) => t.status === "queued");
    // An ask would join the queued turn, and one queued 20 minutes ago or more holds no ask (rule 3).
    if (mine.some((t) => t.status === "queued" && stale(t))) return false;
    const latest = mine[mine.length - 1];
    if (!queued && !mine.some((t) => t.status === "running") && latest?.status === "failed" && !r.dismissedTurns.has(latest.id)) return false;
    return queued || r.used < r.budget;
  }

  private prompts(r: FakeRoom): RoomPrompt[] {
    const out: RoomPrompt[] = [];
    // One question, one prompt (rule C): an ask with an open forward is not a prompt itself.
    for (const m of r.messages) if (!m.ask_to && r.asks.get(m.seq) === "open" && !this.openForward(r, m.seq)) out.push({ kind: "ask", seq: m.seq, seat: m.author });
    // Only a seat's latest turn can wait on the owner: a later turn of the same seat (a retry) ends the wait (store.go laterNone).
    for (const t of r.turns) if (t.status === "failed" && !r.dismissedTurns.has(t.id) && !r.turns.some((x) => x.seat === t.seat && x.id > t.id)) out.push({ kind: "failed", seat: t.seat, turn_id: t.id });
    if (r.budgetBlocked) out.push({ kind: "budget", seat: r.budgetBlocked });
    return out;
  }

  private seatInfo(r: FakeRoom, handle: string): SeatInfo {
    const s = this.seats.get(handle) ?? { handle };
    if (this.omitState) return { handle, ...(s.model ? { model: s.model } : {}), ...(s.repo ? { repo: s.repo } : {}), ...(s.runtime ? { runtime: s.runtime } : {}) };
    const mine = r.turns.filter((t) => t.seat === handle);
    const latest = mine[mine.length - 1];
    const state = r.muted.has(handle) ? "muted" : mine.some((t) => t.status === "running") ? "working" : mine.some((t) => t.status === "queued") ? "waking" : latest?.status === "failed" && !r.dismissedTurns.has(latest.id) ? "unreachable" : s.hasSession === false ? "empty" : "idle";
    return { handle, ...this.aliasOf(s), ...(s.model ? { model: s.model } : {}), ...(s.runtime ? { runtime: s.runtime } : {}), ...(s.repo ? { repo: s.repo } : {}), ...(s.machine_id ? { machine_id: s.machine_id } : {}), ...(s.wake_kind ? { wake_kind: s.wake_kind } : {}), state, ...(state === "waking" && (s.state_detail ?? (s.alive ? "" : s.wake_kind === "t3" ? "daemon not answering" : "not checking")) ? { state_detail: s.state_detail ?? (s.wake_kind === "t3" ? "daemon not answering" : "not checking") } : {}), ...(r.doing.get(handle) ? { doing: r.doing.get(handle)!.doing, doing_at: r.doing.get(handle)!.at } : s.doing ? { doing: s.doing, doing_at: s.doing_at ?? ago(minutes(3)) } : {}), ...(s.busy_until ? { busy_until: s.busy_until } : {}) };
  }

  /** A seat as a list of members shows it: who and where it runs, no state. */
  private plainSeat(handle: string): SeatInfo {
    const s = this.seats.get(handle) ?? { handle };
    return { handle, ...this.aliasOf(s), ...(s.model ? { model: s.model } : {}), ...(s.repo ? { repo: s.repo } : {}), ...(s.machine_id ? { machine_id: s.machine_id } : {}), ...(s.runtime ? { runtime: s.runtime } : {}) };
  }

  private aliasOf(s: Pick<FakeSeat, "alias">): Pick<SeatInfo, "alias"> {
    return s.alias ? { alias: s.alias } : {};
  }

  /** The room's discussion as the wire carries it: the end by time or absence is derived when it is read (discussionState). */
  private discussionWire(r: FakeRoom): RoomDiscussion | undefined {
    const d = r.discussion;
    if (!this.discussionOffered || !d) return undefined;
    const ended = d.ended ?? this.lapsed(d);
    return { until: new Date(d.until).toISOString(), away_at: new Date(d.away).toISOString(), turns_used: d.turns, ...(ended ? { ended_reason: ended } : {}) };
  }

  /** Why a discussion with no stored end has ended by now, or undefined while it is on: the earlier of the two, the time at the same instant. */
  private lapsed(d: FakeDiscussion): string | undefined {
    const now = Date.now();
    if (now >= d.until && d.until <= d.away) return "time";
    if (now >= d.away) return "away";
    return undefined;
  }

  /** Stores an end and writes its line (none for close), as endDiscussion does. */
  private endDiscussion(r: FakeRoom, reason: string): void {
    const d = r.discussion;
    if (!d || d.ended || this.lapsed(d)) return;
    d.ended = reason;
    const why: Record<string, string> = { off: "the owner turned it off", paused: "the room was paused" };
    if (why[reason]) this.say(r.id, "", `Discussion ended: ${why[reason]}. Seat turns left of the budget: ${Math.max(0, r.budget - r.used)} of ${r.budget}.`, { kind: "system", author: undefined, agoMs: 0 });
  }

  summary(r: FakeRoom): RoomSummary {
    const prompts = this.prompts(r);
    const working = r.turns.some((t) => t.status === "queued" || t.status === "running");
    const state = r.status === "closed" ? "closed" : r.status === "paused" ? "paused" : prompts.length > 0 ? "waiting" : working ? "working" : "quiet";
    const first = prompts[0];
    // The server's own words for the first thing waiting (rules.go waitingText).
    const failed = r.turns.find((t) => prompts.some((p) => p.kind === "failed" && p.turn_id === t.id));
    const more = prompts.length - 1;
    const reason = first
      ? (first.kind === "ask" ? `@${first.seat} asked you (#${first.seq})` : first.kind === "failed" ? `@${first.seat}'s turn failed${failed?.reason ? `: ${failed.reason.slice(0, 80)}` : ""}` : `the turn budget is spent for @${first.seat}`) + (more > 0 ? ` and ${more} more` : "")
      : undefined;
    return { id: r.id, name: r.name, ...(r.purpose ? { purpose: r.purpose } : {}), ...(this.omitState ? {} : { state, status: r.status }), ...(state === "waiting" && reason ? { waiting_reason: reason } : {}), ...(r.members.length > 0 ? { member_count: r.members.length } : {}), ...(r.members.length > 0 ? { members: r.members.map((h) => this.plainSeat(h)) } : {}), ...(r.lead ? { lead: r.lead } : {}), ...(this.discussionWire(r) ? { discussion: this.discussionWire(r) } : {}) };
  }

  detail(r: FakeRoom): RoomDetailResponse {
    const ended = r.turns.filter((t) => !["queued", "running"].includes(t.status)).slice(-20);
    const live = r.turns.filter((t) => ["queued", "running"].includes(t.status));
    return {
      room: this.summary(r),
      ...(r.brief ? { brief: { ...r.brief, messages_since: Math.max(0, (r.messages[r.messages.length - 1]?.seq ?? 0) - (r.brief.seq ?? 0)) } } : {}),
      ...(r.members.length > 0 ? { members: r.members.map((h) => this.seatInfo(r, h)) } : {}),
      turn_budget: r.budget,
      turns_used: r.used,
      // The server leaves out what is empty: no last_seq before the first message, no turns, no prompts.
      ...(r.messages.length > 0 ? { last_seq: r.messages[r.messages.length - 1]!.seq } : {}),
      ...(ended.length + live.length > 0 ? { turns: [...ended, ...live].sort((a, b) => a.id - b.id) } : {}),
      ...(this.prompts(r).length > 0 ? { prompts: this.prompts(r) } : {}),
      ...(this.roomInvites(r.id).length > 0 ? { invites: this.roomInvites(r.id).map((i) => publicInvite(i, false)) } : {}),
    };
  }

  // ---- the routes ------------------------------------------------------------------------------------------------------------
  async handle(method: string, rawUrl: string, body?: string): Promise<Reply | undefined> {
    // The server stores where asks to a lead go wherever a turn ends or the lead changes; the fake does it around each request.
    for (const r of this.rooms.values()) this.settleAsks(r);
    const reply = await this.route(method, rawUrl, body);
    for (const r of this.rooms.values()) this.settleAsks(r);
    return reply;
  }

  private async route(method: string, rawUrl: string, body?: string): Promise<Reply | undefined> {
    const url = new URL(rawUrl, "http://x");
    const path = url.pathname;
    if (!path.startsWith("/v1/rooms")) return undefined;
    this.log.push(`${method} ${path}${url.search}`);
    if (this.gate && method === "GET") await this.gate;
    if (method === "GET") return this.get(path, url.searchParams);
    if (method === "POST" && path.startsWith("/v1/rooms/owner/")) return this.owner(path.slice("/v1/rooms/owner/".length), JSON.parse(body ?? "{}") as RoomOwnerRequest);
    // The seat routes a machine token calls (a seat registers, a seat posts): only what a screen's tests need.
    if (method === "POST" && path === "/v1/rooms/seats/take") return this.take(JSON.parse(body ?? "{}") as TakeBody);
    if (method === "POST" && path === "/v1/rooms/request") return this.request(JSON.parse(body ?? "{}"));
    if (method === "POST" && path === "/v1/rooms/relay/claim") return this.claim(JSON.parse(body ?? "{}"));
    if (method === "POST" && path === "/v1/rooms/relay/done") return this.done(JSON.parse(body ?? "{}"));
    if (this.invitesOffered && method === "POST" && path === "/v1/rooms/relay/started") return this.started(JSON.parse(body ?? "{}"));
    if (this.invitesOffered && method === "POST" && path === "/v1/rooms/seats/invites") return this.seatInvites(JSON.parse(body ?? "{}"));
    if (this.invitesOffered && method === "POST" && path === "/v1/rooms/seats/accept") return this.accept(JSON.parse(body ?? "{}"));
    if (method === "POST" && path === "/v1/rooms/post") return this.post(JSON.parse(body ?? "{}") as PostBody);
    return err(405, "method not allowed");
  }

  private get(path: string, q: URLSearchParams): Reply {
    if (path === "/v1/rooms") {
      const closed = q.get("status") === "closed";
      return { json: { rooms: [...this.rooms.values()].filter((r) => (r.status === "closed") === closed).map((r) => this.summary(r)) } };
    }
    // Newest first, the pending ones unless every status is asked for.
    if (path === "/v1/rooms/requests") return { json: { requests: this.requests.filter((r) => q.get("status") === "all" || r.status === "pending").reverse() } };
    const m = /^\/v1\/rooms\/([^/]+)(\/messages)?$/.exec(path);
    const r = m ? this.rooms.get(decodeURIComponent(m[1]!)) : undefined;
    if (!m || !r) return err(404, "no such room");
    if (!m[2]) return { json: this.detail(r) };
    const limit = Number(q.get("limit") ?? 50);
    const since = q.get("since_seq");
    const before = q.get("before_seq");
    if (since !== null && before !== null) return err(400, "since_seq and before_seq together");
    let page: RoomMessageRecord[];
    let hasMore: boolean;
    if (since !== null) {
      page = r.messages.filter((x) => x.seq > Number(since)).slice(0, limit);
      hasMore = false;
    } else {
      const upto = r.messages.filter((x) => before === null || x.seq < Number(before));
      page = upto.slice(-limit);
      hasMore = upto.length > page.length;
    }
    const withAsk = page.map((x) => (this.askState(r, x) ? { ...x, ask: this.askState(r, x) } : x));
    const ids = new Set(page.map((x) => x.turn_id).filter(Boolean));
    const turns = r.turns.filter((t) => ids.has(t.id));
    const resp: RoomMessagesResponse = { messages: withAsk, ...(turns.length > 0 ? { turns } : {}), ...(hasMore ? { has_more_before: true } : {}), ...(r.messages.length > 0 ? { last_seq: r.messages[r.messages.length - 1]!.seq } : {}) } as RoomMessagesResponse;
    return { json: resp };
  }

  /** What the mentions of a message start (rules.go decideMention): a turn for each seat that can be woken, a seat's turns spend budget. */
  private startTurns(r: FakeRoom, byOwner: boolean, seq: number, handles: readonly string[]): { started: string[]; notes: string[] } {
    const started: string[] = [];
    const notes: string[] = [];
    if (r.status !== "open") return { started, notes };
    for (const h of handles) {
      const seat = this.seats.get(h);
      if (h === "owner" || !seat || !r.members.includes(h)) continue;
      const why = this.refusal(r, h, byOwner);
      if (why === "queue") {
        if (!byOwner) r.used++;
        this.turn(r.id, h, "queued", { trigger_seq: seq });
        started.push(h);
        continue;
      }
      if (why.startsWith("the turn budget")) r.budgetBlocked = h;
      notes.push(why === "fold" ? `@${h} already has a turn waiting` : `@${h} was not woken: ${why}${why.startsWith("the turn budget") ? "; the room waits on the owner" : ""}`);
    }
    for (const n of notes) this.say(r.id, "", n, { kind: "system", author: undefined, agoMs: 0 });
    return { started, notes };
  }

  /** decideMention for a seat of an open room: "queue", "fold" (a turn waits already) or the words of the refusal. */
  private refusal(r: FakeRoom, h: string, byOwner: boolean): string {
    const seat = this.seats.get(h);
    if (r.muted.has(h)) return "is muted";
    if (!seat || seat.hasSession === false) return "has no session to wake";
    if (r.turns.some((t) => t.seat === h && t.status === "queued")) return "fold";
    if (!byOwner && r.used >= r.budget) return "the turn budget is spent";
    return "queue";
  }

  /** The turn an approval gives the seat that asked (requests.go wakeAsker): an owner's turn by the rules of an owner's mention, with the line that says what was done; none in a paused room. */
  private wakeAsker(r: FakeRoom, h: string): void {
    if (r.status !== "open") return;
    const why = this.refusal(r, h, true);
    if (why === "queue") this.turn(r.id, h, "queued", { trigger: "owner" });
    else this.say(r.id, "", why === "fold" ? `@${h} already has a turn waiting` : `@${h} was not woken: ${why}`, { kind: "system", author: undefined, agoMs: 0 });
  }

  /** A running turn ended by the room, not by the seat (close, remove): `replied` when the seat posted since it started, else `silent`. */
  private settle(r: FakeRoom, t: RoomTurn, reason: string): void {
    const posted = r.messages.some((m) => m.seq > (this.startSeq.get(t.id) ?? 0) && m.kind === "seat" && m.author === t.seat);
    Object.assign(t, { status: posted ? "replied" : "silent", ...(reason ? { reason } : {}), ended_at: ago(0) });
  }

  private start(r: FakeRoom, t: RoomTurn): void {
    this.startSeq.set(t.id, r.messages[r.messages.length - 1]?.seq ?? 0);
    Object.assign(t, { status: "running", started_at: ago(0) });
  }

  private cancel(t: RoomTurn, reason: string): void {
    Object.assign(t, { status: "cancelled", reason, ended_at: ago(0) });
  }

  /** A t3 seat's machine claims: the queued turns of its seats start, and the machine counts as alive. */
  private claim(b: { machine_id?: string; repos?: string[]; start_sessions?: boolean }): Reply {
    const turns: unknown[] = [];
    // The latest claim says whether the machine allows daemon starts, and in which repos (contract 1.7).
    if (this.invitesOffered) {
      if (b.start_sessions) this.startMachines.set(b.machine_id ?? "", [...(b.repos ?? [])]);
      else this.startMachines.delete(b.machine_id ?? "");
    }
    const starts = b.start_sessions ? this.handOut(b.machine_id ?? "") : [];
    for (const s of this.seats.values()) if (s.wake_kind === "t3" && s.machine_id === b.machine_id) s.alive = true;
    for (const r of this.rooms.values()) {
      for (const t of r.turns) {
        const seat = this.seats.get(t.seat ?? "");
        if (t.status !== "queued" || seat?.wake_kind !== "t3" || seat.machine_id !== b.machine_id) continue;
        if (r.turns.some((x) => x.seat === t.seat && x.status === "running")) continue;
        this.start(r, t);
        const head = `You were woken in the room "${r.id}" as @${t.seat}. `;
        const text = t.trigger === "owner" ? `${head}The owner asked you to take a turn now, even if nothing in the room is new. Read the room and reply there.` : `${head}Read the room, reply there if you have something to add, and otherwise pass.`;
        turns.push({ turn_id: t.id, room: r.id, handle: t.seat, ...(seat.repo ? { repo: seat.repo } : {}), ...(seat.runtime ? { runtime: seat.runtime } : {}), wake_kind: "t3", ...(seat.wake_address ? { wake_address: seat.wake_address } : {}), text, trigger: t.trigger });
      }
    }
    this.changed(undefined);
    return { json: { turns, ...(starts.length > 0 ? { starts } : {}) } };
  }

  /** A daemon's report of a claimed turn: stored while the turn runs, otherwise left as it is (2xx, so the daemon stops retrying). */
  private done(b: { turn_id?: number; ok?: boolean; reason?: string }): Reply {
    if (!Number.isInteger(b.turn_id) || (b.turn_id ?? 0) < 1) return err(400, "turn_id is a whole number from 1 to 9007199254740991");
    for (const r of this.rooms.values()) {
      const t = r.turns.find((x) => x.id === b.turn_id);
      if (!t) continue;
      if (t.status === "running") {
        if (b.ok) this.settle(r, t, "");
        else Object.assign(t, { status: "failed", reason: (b.reason?.replace(/\p{Cc}/gu, " ").replace(new RegExp(BIDI, "gu"), " ").trim() || "the daemon reported a failure").slice(0, 160), ended_at: ago(0) });
        this.changed(r.id);
      }
      return { json: { status: "recorded" } };
    }
    return err(404, "no such turn");
  }

  /** A seat asks to join a room or to have a room made (requests.go requestOp). */
  private request(b: { seat?: string; room?: string; kind?: string; note?: string; name?: string; purpose?: string; members?: string[]; invites?: InviteSpec[] }): Reply {
    if (!b.seat || !this.seats.has(b.seat)) return err(404, "no such seat");
    if (this.invitesOffered && (b.invites?.length || b.kind === "invite")) return this.inviteRequest(b as Required<Pick<typeof b, "seat">> & typeof b);
    if (b.kind !== "join" && b.kind !== "create") return err(400, 'kind must be "join" or "create"');
    const bad = textRefusal("name", b.name, "line") ?? textRefusal("purpose", b.purpose, "note") ?? textRefusal("note", b.note, "note");
    if (bad) return bad;
    const members = [...new Set(b.members ?? [])].sort();
    let x: RoomRequestSummary;
    if (b.kind === "join") {
      if (!b.room) return err(400, "room is required to ask to join");
      const r = this.rooms.get(b.room);
      if (!r || !r.listed) return err(404, "no such room");
      if (r.status === "closed") return err(409, "the room is closed");
      if (r.members.includes(b.seat)) return err(409, "this seat is already a member of the room");
      if (r.removed.has(b.seat)) return err(403, "the owner removed this seat from the room");
      x = { id: "", status: "pending", kind: "join", room: r.id, room_name: r.name, seat: b.seat, ...(b.note ? { note: b.note } : {}), created_at: ago(0) };
    } else {
      if (!b.name) return err(400, "name is required");
      for (const m of members) if (!this.seats.has(m)) return err(404, `no such seat @${m}`);
      x = { id: "", status: "pending", kind: "create", name: b.name, seat: b.seat, ...(b.purpose ? { purpose: b.purpose } : {}), ...(members.length > 0 ? { members } : {}), ...(b.note ? { note: b.note } : {}), created_at: ago(0) };
    }
    const same = this.requests.find((q) => q.seat === b.seat && q.status === "pending" && q.kind === b.kind && (b.kind === "join" ? q.room === b.room : (q.name ?? "").toLowerCase() === (b.name ?? "").toLowerCase()));
    if (same) return { json: { request: same, duplicate: true } };
    if (this.requests.filter((q) => q.seat === b.seat && q.status === "pending").length >= 3) return err(409, "this seat has its limit of pending requests");
    x.id = `rq-${this.nextRequest++}`;
    this.requests.push(x);
    this.changed(undefined);
    return { json: { request: x } };
  }

  private take(b: TakeBody): Reply {
    const handle = b.handle || slug(b.repo);
    if (b.wake_kind !== "t3" && !b.session_id) return err(400, 'session_id is required for wake_kind "poll"');
    if (!/^[a-z0-9][a-z0-9-]{1,39}$/.test(handle)) return err(400, "handle must be 2 to 40 of a-z 0-9 - (starting with a letter or digit) and not a reserved word");
    const seat = this.seats.get(handle);
    if (this.liveInvite(handle)) return err(409, `@${handle} is held by an invite`);
    if (seat) return { json: { seat: { handle, repo: b.repo, machine_id: b.machine_id, runtime: b.runtime }, created: false } };
    this.seat({ handle, repo: b.repo, machine_id: b.machine_id, runtime: b.runtime, wake_kind: b.wake_kind ?? "poll", ...(b.wake_address ? { wake_address: b.wake_address } : {}), hasSession: !!b.session_id, ...(b.session_id ? { session_id: b.session_id } : {}) });
    return { json: { seat: { handle, repo: b.repo, machine_id: b.machine_id, runtime: b.runtime }, created: true } };
  }

  /** A seat's post: its message, the end of its own turn, and the turns its mentions start (each spends budget). */
  private post(b: PostBody): Reply {
    const r = this.rooms.get(b.room);
    if (!r) return err(404, "no such room");
    if (!b.id || !b.text) return err(400, "id and text are required");
    if (!this.seats.has(b.seat)) return err(404, "no such seat");
    if (!r.members.includes(b.seat)) return err(403, "that seat is not in the room");
    if (this.seats.get(b.seat)?.muted) return err(403, "the seat is muted");
    if (r.status === "closed") return err(409, "the room is closed");
    const held = this.sent.get(`${r.id}\u0000${b.seat}\u0000${b.id}`);
    if (held) return held.text === b.text ? { json: { seq: held.seq, duplicate: true } } : err(409, "that id was used for other text");
    if (b.forward && this.invitesOffered) {
      if (r.lead !== b.seat) return err(403, "only the room's lead can pass an ask on");
      const asked = r.messages.find((x) => x.seq === b.forward);
      if (asked && r.asks.get(asked.seq) === "open" && !asked.ask_to && !asked.forward && asked.author !== b.seat) return err(409, `#${b.forward} went to the owner, not to you`, "it needs nothing from you: the owner answers it");
      if (!asked || asked.ask_to !== b.seat || r.asks.get(asked.seq) !== "open") return err(409, `#${b.forward} is not an open ask to you`, "forward an ask a member sent you that is still open");
      // One question, one prompt (rule C): an ask that has an open forward is not forwarded again.
      const open = this.openForward(r, asked.seq);
      if (open) return err(409, `#${b.forward} is forwarded already, in #${open.seq}`);
    }
    const fwd = b.forward && this.invitesOffered ? { forward: b.forward } : {};
    const m = this.say(r.id, b.seat, b.text, { agoMs: 0, ...(b.doing ? { doing: b.doing } : {}), ...fwd });
    if (m.forward) delete m.ask_to;
    this.sent.set(`${r.id}\u0000${b.seat}\u0000${b.id}`, { text: b.text, seq: m.seq });
    if (b.doing) r.doing.set(b.seat, { doing: b.doing, at: ago(0) });
    // A post ends a queued turn, and a running turn of a poll seat; a t3 seat's running turn ends with its daemon's report.
    const poll = this.seats.get(b.seat)?.wake_kind !== "t3";
    for (const t of r.turns) if (t.seat === b.seat && (t.status === "queued" || (t.status === "running" && poll))) Object.assign(t, { status: "replied", ended_at: ago(0) });
    const lead = r.lead ?? "";
    const away = !m.ask_to && !!lead && lead !== b.seat && !m.forward && (m.mentions ?? []).includes("owner") && !this.ownerCaused(r, b.seat) && !this.leadCanAnswer(r);
    const notes: string[] = away ? [`@${lead}, the room's lead, cannot answer now, so your ask went to the owner`] : [];
    const started: string[] = [];
    // An ask to the lead queues the lead's turn, or joins the one it has queued (leadCanAnswer made that decision); then the mentions start theirs (seatroutes.go postOp).
    if (m.ask_to) {
      if (r.turns.some((t) => t.seat === lead && t.status === "queued")) this.say(r.id, "", `@${lead} already has a turn waiting`, { kind: "system", author: undefined, agoMs: 0 });
      else {
        r.used++;
        this.turn(r.id, lead, "queued", { trigger_seq: m.seq });
        started.push(lead);
      }
      notes.push(`your ask went to @${lead}, the room's lead, who answers it or passes it on to the owner`);
    }
    const res = this.startTurns(r, false, m.seq, (m.mentions ?? []).filter((h) => h !== m.ask_to));
    started.push(...res.started);
    notes.push(...res.notes);
    this.changed(r.id);
    return { json: { seq: m.seq, ...(started.length > 0 ? { started: started.map((seat) => ({ seat })) } : {}), ...(notes.length > 0 ? { notes } : {}) } };
  }

  // ---- invites (contract 1.7) --------------------------------------------------------------------------------------------
  private turnLimit(): number {
    return this.invitesOffered ? 30 : 10;
  }

  private roomInvites(room: string): FakeInvite[] {
    return this.invites.filter((i) => i.room === room && (i.status === "pending" || i.status === "open"));
  }

  private liveInvite(handle: string): FakeInvite | undefined {
    return this.invites.find((i) => i.seat === handle && (i.status === "pending" || i.status === "open"));
  }

  /** The InviteSpec rules of rooms_invites.go, in its order; nothing is stored when one fails. */
  private checkInvites(specs: readonly InviteSpec[]): Reply | undefined {
    const seen = new Set<string>();
    for (const i of specs) {
      if (!/^[a-z0-9][a-z0-9-]{1,39}$/.test(i.seat ?? "") || RESERVED.includes(i.seat)) return err(400, `invite seat "${i.seat ?? ""}" is not a handle a seat can take`);
      if (seen.has(i.seat)) return err(400, `@${i.seat} is invited twice`);
      seen.add(i.seat);
      if (this.seats.has(i.seat) || this.liveInvite(i.seat)) return err(409, `@${i.seat} is taken by a seat or an invite`);
      if (new TextEncoder().encode(i.brief ?? "").length > 512) return err(413, "brief is over 512 bytes");
      for (const v of [i.machine_id, i.repo, i.provider, i.model]) if (v !== undefined && !SAFE_ID.test(v)) return err(400, "machine_id, repo, provider and model are 1 to 128 of A-Z a-z 0-9 . _ : @ + ~ -");
      if ((i.provider || i.model) && !i.auto_start) return err(400, "provider and model need auto_start");
      if (!i.provider !== !i.model) return err(400, "provider and model go together: give both or neither");
      if (i.auto_start && !i.repo) return err(400, "auto_start needs repo");
      if (i.auto_start) {
        const repos = this.startMachines.get(i.machine_id ?? "");
        if (!repos) return err(409, `machine ${i.machine_id} does not allow daemon starts`);
        if (!repos.includes(i.repo!)) return err(409, `machine ${i.machine_id} does not list repo ${i.repo}`);
      }
    }
    return undefined;
  }

  private makeInvite(room: string, i: InviteSpec, request: string | undefined, askedBy?: string): FakeInvite {
    const id = fakeInviteId(this.nextInvite++);
    const x: FakeInvite = { ...i, id, room, status: "pending", code: `${id}.${base32(`code ${id}`, 26)}`, ...(askedBy ? { asked_by: askedBy } : {}), ...(request ? { request } : {}) };
    this.invites.push(x);
    return x;
  }

  private openInvite(i: FakeInvite): FakeInvite {
    return Object.assign(i, { status: "open", expires_at: new Date(Date.parse(ago(0)) + 24 * 3600_000).toISOString(), ...(i.auto_start ? { start: "waiting" } : {}) });
  }

  /** A daemon's report of a start (relay/started), for tests: started, or failed with a reason; the invite stays open. */
  startResult(invite: string, ok: boolean, reason = ""): void {
    const i = this.invites.find((x) => x.id === invite);
    if (!i) throw new Error(`no fake invite ${invite}`);
    Object.assign(i, { reported: true }, ok ? { start: "started" } : { start: "failed", reason });
    this.changed(i.room);
  }

  /** The daemon starts a claim hands out: each waiting start of an open invite on that machine, in a repo the claim lists, once. */
  private handOut(machine: string): FakeStart[] {
    const repos = this.startMachines.get(machine) ?? [];
    const out: FakeStart[] = [];
    for (const i of this.invites) {
      if (i.status !== "open" || !i.auto_start || i.start !== "waiting" || i.machine_id !== machine || !repos.includes(i.repo ?? "")) continue;
      i.start = "starting";
      out.push({ invite: i.id, room: i.room ?? "", seat: i.seat, code: i.code, repo: i.repo ?? "", ...(i.provider ? { provider: i.provider } : {}), ...(i.model ? { model: i.model } : {}) });
      this.changed(i.room);
    }
    return out;
  }

  /** relay/started: the result of a start this fake handed out, recorded once; a repeat or an ended invite changes nothing (2xx). */
  private started(b: { invite?: string; machine_id?: string; ok?: boolean; reason?: string; thread_id?: string }): Reply {
    const i = this.invites.find((x) => x.id === b.invite);
    if (!i || !i.auto_start || !i.start || i.start === "waiting") return err(404, "no such start");
    if (i.machine_id !== b.machine_id) return err(403, `the invite is for machine ${i.machine_id}`);
    // Recorded once, while the invite is open or accepted (rule F).
    if (!i.reported && (i.status === "open" || i.status === "accepted")) {
      i.reported = true;
      if (b.ok) Object.assign(i, { start: "started", ...(b.thread_id ? { thread_id: b.thread_id } : {}) });
      else Object.assign(i, { start: "failed", reason: (b.reason?.replace(/\p{Cc}/gu, " ").trim() || "the daemon reported a failure").slice(0, 160) });
      this.changed(i.room);
    }
    return { json: { status: "recorded" } };
  }

  /** seats/invites: what a seat asked for, pending or open, with the code of an open one (of a daemon start, only once it failed). */
  private seatInvites(b: { seat?: string; room?: string }): Reply {
    if (!b.seat || !this.seats.has(b.seat)) return err(404, "no such seat");
    const mine = this.invites.filter((i) => i.asked_by === b.seat && (i.status === "pending" || i.status === "open") && (!b.room || i.room === b.room));
    return { json: { invites: mine.map((i) => publicInvite(i, i.status === "open" && (!i.auto_start || i.start === "failed"))) } };
  }

  /** seats/accept (AcceptInviteRequest's checks, in its order): the session that redeems a code takes the invite's seat in its room. */
  private accept(b: { code?: string; machine_id?: string; repo?: string; runtime?: string; session_id?: string; wake_address?: string; wake_kind?: "t3" | "poll" }): Reply {
    const key = (s: { session_id?: string; wake_address?: string; wake_kind?: string }) => (s.wake_kind === "t3" ? s.wake_address : s.session_id);
    const reply = (i: FakeInvite): Reply => ({ json: { seat: this.plainSeat(i.seat), room: this.summary(this.must(i.room ?? "")), invite: publicInvite(i, false) } });
    const done = this.invites.find((i) => i.status === "accepted" && i.code === b.code);
    if (done) {
      const s = this.seats.get(done.seat);
      if (s && key(s) === key(b) && s.machine_id === b.machine_id) return reply(done);
      if (!s) return err(404, "no such open invite with that code", NO_CODE);
    }
    const i = this.invites.find((x) => x.status === "open" && x.code === b.code);
    if (!i) return err(404, "no such open invite with that code", NO_CODE);
    if (i.machine_id !== b.machine_id) return err(403, `the invite is for machine ${i.machine_id}`);
    const held = [...this.seats.values()].find((s) => s.machine_id === b.machine_id && !!key(b) && key(s) === key(b));
    if (held) return err(409, `this session already holds the seat @${held.handle}`, `ask the owner or the room's lead to add @${held.handle} to the room instead`);
    const r = this.must(i.room ?? "");
    if (r.members.length >= 50) return err(409, "the room is full");
    this.seat({ handle: i.seat, repo: b.repo, machine_id: b.machine_id, runtime: b.runtime, wake_kind: b.wake_kind ?? "poll", hasSession: true, ...(b.session_id ? { session_id: b.session_id } : {}), ...(b.wake_address ? { wake_address: b.wake_address } : {}) });
    r.members.push(i.seat);
    i.status = "accepted";
    delete i.expires_at;
    this.changed(r.id);
    return reply(i);
  }

  /** A create request with invites, or a lead's invite request (requests.go, contract 1.7). */
  private inviteRequest(b: { seat: string; room?: string; kind?: string; name?: string; purpose?: string; members?: string[]; note?: string; invites?: InviteSpec[] }): Reply {
    const specs = (b.invites ?? []).map((i) => ({ ...i, machine_id: i.machine_id || this.seats.get(b.seat)?.machine_id }));
    if (b.kind === "join") return err(400, "a join request holds no invites");
    if (b.kind === "invite") {
      const r = this.rooms.get(b.room ?? "");
      if (!r) return err(404, "no such room");
      if (r.lead !== b.seat) return err(403, "only the room's lead may ask for invites");
      if (specs.length < 1 || specs.length > 5) return err(400, "invites holds 1 to 5 invites");
    } else if (b.kind !== "create") return err(400, 'kind must be "join", "create" or "invite"');
    else if (specs.length + (b.members ?? []).length > 5) return err(400, "members and invites are at most 5 together");
    const bad = this.checkInvites(specs);
    if (bad) return bad;
    const r = b.kind === "invite" ? this.rooms.get(b.room!) : undefined;
    const x: RoomRequestSummary = { id: `rq-${this.nextRequest++}`, status: "pending", kind: b.kind, seat: b.seat, ...(r ? { room: r.id, room_name: r.name } : { name: b.name }), ...(b.purpose ? { purpose: b.purpose } : {}), ...(b.members?.length ? { members: [...b.members].sort() } : {}), ...(b.note ? { note: b.note } : {}), invites: specs, created_at: ago(0) };
    for (const i of specs) this.makeInvite(r?.id ?? "", i, x.id, b.seat);
    this.requests.push(x);
    this.changed(r?.id);
    return { json: { request: x } };
  }

  private inviteAction(action: string, id: string | undefined): Reply {
    const i = this.invites.find((x) => x.id === id);
    if (!i) return err(404, "no such invite");
    if (action === "show_invite") {
      return { json: { room: i.room, invites: [publicInvite(i, i.status === "open")] } };
    }
    if (i.status === "accepted" || i.status === "expired") return err(409, `the invite is ${i.status}`);
    i.status = "revoked";
    this.changed(i.room);
    return { json: { room: i.room } };
  }

  private changed(room?: string): void {
    this.onChange(room);
  }

  private closed(): Reply {
    return { status: 409, json: { error: "the room is closed", hint: "a closed room keeps its transcript and briefing and takes nothing more" } };
  }

  private owner(action: string, b: RoomOwnerRequest): Reply {
    const refused = this.refuse.get(action);
    if (refused) return refused;
    const known = ["create", "add_member", "remove_member", "send", "force_turn", "pause", "close", "mute", "delete_seat", "set_budget", "dismiss", "confirm_request", "deny_request", ...(this.invitesOffered ? ["invite", "show_invite", "revoke_invite", "set_lead"] : []), ...(this.discussionOffered ? ["discuss"] : []), ...(this.aliasOffered ? ["set_alias"] : [])];
    if (!known.includes(action)) return err(404, "no such action");
    this.log.push(`ACTION ${action} ${JSON.stringify(b)}`);
    if (action === "create") {
      if (!b.name) return err(400, "name is required");
      const bad = textRefusal("name", b.name, "line") ?? textRefusal("purpose", b.purpose, "note");
      if (bad) return bad;
      if (b.budget !== undefined && (b.budget < 0 || b.budget > this.turnLimit())) return err(400, `budget must be 0 to ${this.turnLimit()}`);
      const id = roomIdFor(b.name);
      const members = [...new Set(b.members ?? [])].sort();
      for (const m of members) if (!this.seats.has(m)) return err(404, "no such seat");
      if (this.rooms.has(id) || [...this.rooms.values()].some((x) => x.name === b.name)) return err(409, "a room with that name or id exists");
      this.room(id, b.name, members, { purpose: b.purpose, budget: b.budget ?? 6, listed: !!b.listed });
      this.changed(id);
      return { json: { room: id } satisfies RoomOwnerResponse };
    }
    if (action === "delete_seat") return this.deleteSeat(b.seat);
    if (action === "set_alias") return this.setAlias(b);
    if (action === "show_invite" || action === "revoke_invite") return this.inviteAction(action, b.invite);
    if (action === "confirm_request" || action === "deny_request") return this.decide(action === "confirm_request", b);
    if (action === "dismiss" && (b.seq ? 1 : 0) + (b.turn_id ? 1 : 0) !== 1) return err(400, "send either seq (an ask) or turn_id (a failed turn), not both and not neither");
    if (action === "pause" && (!b.room || b.on === undefined)) return err(400, "room and on are required");
    const r = b.room ? this.rooms.get(b.room) : undefined;
    if (!r) return err(404, "no such room");
    // A closed room takes nothing more, except that it can be closed again, an ask or a failed turn can be dismissed, and a send can be repeated.
    if (r.status === "closed" && !["close", "dismiss", "send"].includes(action)) return this.closed();
    const seat = b.seat ? this.seats.get(b.seat) : undefined;
    const needSeat = (): Reply | undefined => (!b.seat ? err(400, "seat is required") : !seat ? err(404, "no such seat") : undefined);
    switch (action) {
      case "add_member": {
        const bad = needSeat();
        if (bad) return bad;
        if (r.members.includes(b.seat!)) return err(409, "the seat is already a member");
        r.members.push(b.seat!);
        r.removed.delete(b.seat!); // a seat added back keeps its mute
        break;
      }
      case "remove_member": {
        const bad = needSeat();
        if (bad) return bad;
        if (!r.members.includes(b.seat!)) {
          if (r.removed.has(b.seat!)) break;
          return err(404, "the seat is not a member of this room");
        }
        r.members = r.members.filter((h) => h !== b.seat);
        r.removed.add(b.seat!);
        if (r.lead === b.seat) r.lead = undefined;
        for (const t of r.turns) {
          if (t.seat !== b.seat) continue;
          if (t.status === "queued") this.cancel(t, "the owner removed the seat from the room");
          else if (t.status === "running") this.settle(r, t, "");
        }
        break;
      }
      case "pause":
        if ((b.on ? "paused" : "open") === r.status) break;
        r.status = b.on ? "paused" : "open";
        if (b.on) this.endDiscussion(r, "paused");
        if (b.on) for (const t of r.turns) if (t.status === "queued") this.cancel(t, "the room is paused");
        break;
      case "close":
        if (r.status === "closed") break;
        this.endDiscussion(r, "closed");
        r.status = "closed";
        for (const i of this.roomInvites(r.id)) i.status = "revoked";
        for (const t of r.turns) {
          if (t.status === "queued") this.cancel(t, "the room was closed");
          else if (t.status === "running") this.settle(r, t, "the room was closed");
        }
        break;
      case "mute": {
        const bad = needSeat();
        if (bad) return bad;
        if (b.on === undefined) return err(400, "on is required");
        if (!r.members.includes(b.seat!)) return err(404, "the seat is not a member of this room");
        if (r.muted.has(b.seat!) === b.on) break;
        if (b.on) {
          r.muted.add(b.seat!);
          for (const t of r.turns) if (t.seat === b.seat && t.status === "queued") this.cancel(t, "the seat is muted");
        } else r.muted.delete(b.seat!);
        break;
      }
      case "set_budget":
        if (b.budget === undefined || b.budget < 0 || b.budget > this.turnLimit()) return err(400, `budget must be 0 to ${this.turnLimit()}`);
        r.budget = b.budget;
        r.used = 0;
        r.budgetBlocked = undefined;
        break;
      case "dismiss": {
        if (b.turn_id) {
          const t = r.turns.find((x) => x.id === b.turn_id);
          if (!t) return err(404, "no such turn");
          if (r.dismissedTurns.has(t.id)) break;
          if (t.status !== "failed") return err(409, "only a failed turn waits on the owner");
          r.dismissedTurns.add(t.id);
          break;
        }
        const state = r.asks.get(b.seq ?? 0);
        if (!state) return err(404, "no such ask");
        if (state === "dismissed") break;
        if (state !== "open") return err(409, "the ask was answered already");
        this.endAsks(r, [b.seq!], "dismissed"); // an ask and its forwards end together
        break;
      }
      case "force_turn": {
        const bad = needSeat();
        if (bad) return bad;
        if (r.turns.some((t) => t.seat === b.seat && t.status === "running")) return err(409, `@${b.seat} already has a turn running in the room`);
        if (!r.members.includes(b.seat!)) return { status: 409, json: { error: `@${b.seat} is not in the room`, hint: "add it first" } };
        if (r.status === "paused") return { status: 409, json: { error: "the room is paused", hint: "resume it first" } };
        const why = this.refusal(r, b.seat!, true);
        if (why !== "queue") return err(409, why === "fold" ? `@${b.seat} already has a turn waiting` : `@${b.seat} was not woken: ${why}`);
        const t = this.turn(r.id, b.seat!, "queued", { trigger: "owner" });
        this.changed(r.id);
        return { json: { room: r.id, turn_id: t.id } };
      }
      case "set_lead": {
        if (b.seat && !seat) return err(404, "no such seat");
        if (b.seat && !r.members.includes(b.seat)) return err(409, `@${b.seat} is not a member of the room`);
        if (r.lead !== b.seat) r.lead = undefined;
        if (b.seat) r.lead = b.seat;
        break;
      }
      case "invite": {
        const specs = b.invites ?? [];
        if (specs.length < 1 || specs.length > 5) return err(400, "invites holds 1 to 5 invites");
        if (specs.some((i) => !i.machine_id)) return err(400, "machine_id is required for an invite by the owner");
        const bad = this.checkInvites(specs);
        if (bad) return bad;
        const made = specs.map((i) => this.openInvite(this.makeInvite(r.id, i, undefined)));
        this.changed(r.id);
        return { json: { room: r.id, invites: made.map((i) => publicInvite(i, true)) } satisfies RoomOwnerResponse };
      }
      case "discuss": {
        if (b.minutes === undefined) return err(400, "minutes is required");
        if (!Number.isInteger(b.minutes) || b.minutes < 0 || b.minutes > 120) return err(400, "minutes must be 0 to 120");
        const d = r.discussion;
        const on = !!d && !d.ended && !this.lapsed(d);
        if (d && !d.ended && this.lapsed(d)) d.ended = this.lapsed(d); // the lazy end is stored first, by every write
        if (b.minutes === 0) {
          if (on) this.endDiscussion(r, "off");
          break;
        }
        if (r.status === "paused") return { status: 409, json: { error: "the room is paused", hint: "resume it first" } };
        const now = Date.now();
        const until = now + minutes(b.minutes);
        if (on && d) {
          const longer = until >= d.until;
          d.until = until;
          d.away = Math.max(d.away, now + minutes(15));
          this.say(r.id, "", `Discussion ${longer ? "extended" : "shortened"}: it now ends at ${new Date(until).toISOString()} (${d.turns} of 60 turns used).`, { kind: "system", author: undefined, agoMs: 0 });
        } else {
          r.discussion = { until, away: now + minutes(15), turns: 0 };
          this.say(r.id, "", `Discussion on until ${new Date(until).toISOString()}: every message reaches every seat, and a seat replies only when it adds something new. It ends then, at 60 turns, or after 15 minutes without a word from the owner in the browser.`, { kind: "system", author: undefined, agoMs: 0 });
        }
        break;
      }
      case "send": {
        if (!b.id) return err(400, "id is required: 1 to 128 of A-Z a-z 0-9 . _ : @ + ~ -");
        if (!b.text) return err(400, "text is required");
        const badText = textRefusal("text", b.text, "body");
        if (badText) return badText;
        if (new TextEncoder().encode(b.text).length > 16384) return err(413, "text is over 16 KiB");
        const held = this.sent.get(`${r.id}\u0000${b.id}`);
        if (held) return held.text === b.text ? { json: { room: r.id, seq: held.seq, duplicate: true } } : err(409, "a different message with this id is already stored");
        if (r.status === "closed") return this.closed();
        // An answer to a lead's forward (it mentions the lead) also starts a turn for the seat that asked first.
        const m = this.say(r.id, "owner", b.text, { agoMs: 0 });
        // The answer to a forward also gives the seat that asked first a turn (rule E).
        const askers = this.lastAnswered.filter((e) => e.forward).map((e) => r.messages.find((x) => x.seq === e.forward)?.author ?? "");
        this.sent.set(`${r.id}\u0000${b.id}`, { text: b.text, seq: m.seq });
        r.used = 0;
        r.budgetBlocked = undefined;
        // A word from the person in the browser moves the away time to 15 minutes after it, never earlier.
        if (r.discussion && !r.discussion.ended && !this.lapsed(r.discussion)) r.discussion.away = Math.max(r.discussion.away, Date.now() + minutes(15));
        this.startTurns(r, true, m.seq, [...new Set([...(m.mentions ?? []), ...askers.filter(Boolean)])]);
        this.changed(r.id);
        return { json: { room: r.id, seq: m.seq } };
      }
    }
    this.changed(r.id);
    return { json: { room: r.id } };
  }

  /** set_alias (alias.go): the handle rule, a reserved name (400), another seat's handle or shown name (409); a line in each open room. */
  private setAlias(b: RoomOwnerRequest): Reply {
    if (!b.seat) return err(400, "seat is required");
    const seat = this.seats.get(b.seat);
    if (!seat) return err(404, "no such seat");
    const alias = b.alias ?? "";
    if (alias === (seat.alias ?? "")) return { json: {} };
    if (alias) {
      if (!/^[a-z0-9][a-z0-9-]{1,39}$/.test(alias) || alias.endsWith("-") || RESERVED.includes(alias)) return err(400, "alias must be 2 to 40 of a-z 0-9 - (starting with a letter or digit) and not a reserved word");
      const reserved = RESERVED.find((x) => alias.startsWith(`${x}-`));
      if (reserved) return err(400, `the alias ${alias} passes for the reserved name ${reserved}`, `choose a name that does not start with ${reserved}`);
      const other = [...this.seats.keys()].filter((h) => h !== seat.handle && (alias === h || alias.startsWith(`${h}-`))).sort((x, y) => y.length - x.length)[0];
      if (other) return err(409, `the alias ${alias} passes for @${other}`, `choose a name that does not start with ${other}`);
      if ([...this.seats.values()].some((x) => x.handle !== seat.handle && x.alias === alias)) return err(409, `the name ${alias} is taken`, "choose another name");
    }
    seat.alias = alias || undefined;
    const line = alias ? `@${seat.handle} is now shown as ${alias} (mention it as @${seat.handle})` : `@${seat.handle} is no longer shown by another name`;
    for (const r of this.rooms.values()) {
      if (r.status === "closed" || !r.members.includes(seat.handle)) continue;
      this.say(r.id, "", line, { kind: "system", author: undefined, agoMs: 0 });
      this.changed(r.id);
    }
    return { json: {} };
  }

  /** delete_seat: the seat and its memberships go; what waited on the owner for it is cleared (owner.go applyDeleteSeat). */
  private deleteSeat(handle: string | undefined): Reply {
    if (!handle || !this.seats.has(handle)) return err(404, "no such seat");
    for (const r of this.rooms.values()) if (r.turns.some((t) => t.seat === handle && t.status === "running")) return err(409, `@${handle} has a turn running`);
    for (const r of this.rooms.values()) {
      for (const t of r.turns) {
        if (t.seat !== handle) continue;
        if (t.status === "queued") this.cancel(t, "the seat was deleted");
        if (t.status === "failed") r.dismissedTurns.add(t.id);
      }
      // Its forwards end alone, so the asks they pass on become the owner's (rule C); its other asks end with their forwards.
      for (const m of r.messages) if (m.author === handle && m.forward && r.asks.get(m.seq) === "open") r.asks.set(m.seq, "dismissed");
      this.endAsks(r, r.messages.filter((m) => m.author === handle && r.asks.get(m.seq) === "open").map((m) => m.seq), "dismissed");
      if (r.budgetBlocked === handle) r.budgetBlocked = undefined;
      if (r.lead === handle) r.lead = undefined;
      r.members = r.members.filter((h) => h !== handle);
      r.muted.delete(handle);
    }
    for (const x of this.requests) {
      if (x.seat === handle && x.status === "pending") Object.assign(x, { status: "denied", reason: "the seat was deleted" });
      else if (x.status === "pending" && x.kind === "create" && x.members?.includes(handle)) {
        x.members = x.members.filter((m) => m !== handle);
        if (x.members.length === 0) delete x.members;
      }
    }
    for (const i of this.invites) if (i.asked_by === handle && (i.status === "pending" || i.status === "open")) i.status = "revoked";
    this.seats.delete(handle);
    this.changed(undefined);
    return { json: {} };
  }

  /** confirm_request and deny_request: only a pending request can be decided. */
  private decide(confirm: boolean, b: RoomOwnerRequest): Reply {
    if (!b.request) return err(400, "request is required: the id of a request, rq-<number>");
    const req = this.requests.find((x) => x.id === b.request);
    if (!req) return err(404, "no such request");
    if (req.status !== "pending") return err(409, `the request is ${req.status}, not pending`);
    if (!confirm) {
      const bad = textRefusal("reason", b.reason, "note");
      if (bad) return bad;
      Object.assign(req, { status: "denied", ...(b.reason ? { reason: b.reason } : {}) });
      for (const i of this.invites) if (i.request === req.id && i.status === "pending") i.status = "revoked";
      this.changed(req.room);
      return { json: { request: { ...req } } };
    }
    if (req.seat && !this.seats.has(req.seat)) return err(409, "the seat no longer exists");
    let result: string;
    if (req.kind === "join") {
      const r = req.room ? this.rooms.get(req.room) : undefined;
      if (!r) return err(409, "the room no longer exists");
      if (r.status === "closed") return this.closed();
      if (req.seat && !r.members.includes(req.seat)) r.members.push(req.seat);
      if (req.seat) this.wakeAsker(r, req.seat);
      result = r.id;
    } else if (req.kind === "invite") {
      const r = this.rooms.get(req.room ?? "");
      if (!r || r.status === "closed") return this.closed();
      result = r.id;
    } else {
      // A proposed room is made with the seat that asked and the proposed seats that exist; a seat that is gone is named in a system line (requests.go applyConfirmRequest).
      const id = roomIdFor(req.name ?? "");
      if (this.rooms.has(id)) return err(409, "a room with that name or id exists");
      const proposed = ((req as { members?: string[] }).members ?? []).filter((m) => m !== req.seat);
      const members = [...new Set([...(req.seat ? [req.seat] : []), ...proposed.filter((m) => this.seats.has(m))])].sort();
      this.room(id, req.name ?? id, members, { purpose: (req as { purpose?: string }).purpose, ...(this.invitesOffered && req.seat ? { lead: req.seat } : {}) });
      for (const i of this.invites) if (i.request === req.id) i.room = id;
      for (const m of proposed.filter((x) => !this.seats.has(x))) this.say(id, "", `@${m} no longer exists, so it was not added`, { kind: "system", author: undefined, agoMs: 0 });
      if (req.seat) this.wakeAsker(this.must(id), req.seat);
      result = id;
    }
    for (const i of this.invites) if (i.request === req.id && i.status === "pending") this.openInvite(i);
    Object.assign(req, { status: "approved", result_room: result });
    this.changed(result);
    // The answer's room_name is the list's: the name of the request's room, none for a create request (its name is `name`).
    return { json: { room: result, request: { ...req } } };
  }
}

/** A plausible world: one room waiting on the owner, one working, one quiet, one paused, a closed one, a request. */
export function exampleRooms(): FakeRooms {
  const f = new FakeRooms();
  f.seat({ handle: "alpha", model: "model-x", runtime: "runtime-one", repo: "example-app", machine_id: "workstation-a", wake_kind: "t3", doing: "Rewriting the loader" })
    .seat({ handle: "beta", model: "model-y", runtime: "runtime-two", repo: "example-lib", machine_id: "workstation-b", wake_kind: "poll" })
    .seat({ handle: "gamma", model: "model-x", runtime: "runtime-one", repo: "example-app", machine_id: "build-host", wake_kind: "t3" })
    .seat({ handle: "delta", model: "model-z", runtime: "runtime-three", repo: "example-docs", machine_id: "workstation-a", hasSession: false })
    .seat({ handle: "zeta", model: "model-z", runtime: "runtime-three", repo: "example-tools", machine_id: "workstation-b", wake_kind: "poll" })
    .seat({ handle: "epsilon", model: "model-y", runtime: "runtime-two", repo: "example-app", machine_id: "workstation-b", muted: true });
  const rel = f.room(`${FIXTURE_MARKER}-release-review`, "Release review", ["alpha", "beta", "gamma", "delta", "epsilon"], { purpose: "Review the 2.0 release notes and the migration guide.", brief: { summary: "We are checking the migration guide against the changelog. alpha owns the loader rewrite; beta reviews the docs.", updated_at: ago(minutes(12)), author: "alpha", seq: 5 } });
  f.say(rel.id, "owner", "Please review the release notes. @alpha take the loader, @beta the docs.", { agoMs: minutes(95) });
  f.say(rel.id, "alpha", "On it. I will start with the loader rewrite.", { agoMs: minutes(94), doing: "Rewriting the loader" });
  f.say(rel.id, "alpha", "Loader done in #1's scope; tests pass.\n\n```\ngo test ./...\nok  example/loader 0.4s\n```", { agoMs: minutes(92) });
  f.say(rel.id, "beta", "Docs read through. One question for you.", { agoMs: minutes(40) });
  f.say(rel.id, "beta", "@owner should the migration guide mention the removed flag? #4 shows the old text.", { agoMs: minutes(39) });
  f.turn(rel.id, "gamma", "failed", { reason: "the session did not answer", ended_at: ago(minutes(5)) });
  f.requests.push({ id: `${FIXTURE_MARKER}-req-1`, status: "pending", kind: "join", room: rel.id, room_name: "Release review", seat: "zeta", note: "I maintain the changelog tooling and can check the notes.", created_at: ago(minutes(30)) });
  const work = f.room(`${FIXTURE_MARKER}-docs-sweep`, "Docs sweep", ["alpha", "beta"], { purpose: "Fix broken links." });
  f.say(work.id, "owner", "@alpha check the links in the guide.", { agoMs: minutes(3) });
  f.turn(work.id, "alpha", "running", { started_at: ago(minutes(1)) });
  const quiet = f.room(`${FIXTURE_MARKER}-planning`, "Planning", ["beta"], {});
  f.say(quiet.id, "owner", "Nothing needed here.", { agoMs: minutes(600) });
  f.room(`${FIXTURE_MARKER}-holding`, "On hold", ["alpha"], { status: "paused" });
  f.room(`${FIXTURE_MARKER}-old-sprint`, "Old sprint", ["alpha"], { status: "closed", brief: { summary: "Shipped.", updated_at: ago(minutes(5000)), author: "alpha", seq: 1 } });
  return f;
}
