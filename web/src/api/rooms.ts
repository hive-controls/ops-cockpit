// Rooms: every read is a GET, and every write is an owner action. The page that
// shows a room only ever calls the GETs below; a person looking at a room moves
// no seat's read cursor (UI spec CR-1, rooms design 3.4). Owner actions are the
// one set of POSTs, each with its own parity row.
import { useQuery, type QueryClient, type QueryKey } from "@tanstack/react-query";
import {
  QueryBeforeSeq,
  QueryLimit,
  QuerySinceSeq,
  QueryStatus,
  RoomMessagesDefaultLimit,
  RoomMessagesMaxLimit,
  RoomStatusClosed,
  type RoomDetailResponse,
  type RoomListResponse,
  type RoomMessageRecord,
  type RoomMessagesResponse,
  type RoomOwnerRequest,
  type RoomOwnerResponse,
  type RoomRequestListResponse,
  type RoomRequestSummary,
  type RoomSummary,
  type RoomTurn,
} from "../generated/cockpitapi";
import { request } from "./http";

/** Every rooms query key starts here; a `rooms` wake refetches what is under it (live/wake.ts). */
export const roomsKey = ["rooms"] as const;
export const roomsListKey = ["rooms", "list"] as const;
export const roomsClosedKey = ["rooms", "list", "closed"] as const;
export const roomRequestsKey = ["rooms", "requests"] as const;
export const roomDetailKey = (id: string) => ["rooms", "detail", id] as const;
export const roomMessagesKey = (id: string) => ["rooms", "messages", id] as const;

/**
 * The query keys a `rooms` wake refetches. A wake with a room id wakes the list, the requests and that room's detail
 * and transcript; one with no id (a seat with no room) wakes everything under rooms. The requests stay in the per-room wake:
 * a seat's new request wakes with no id, but deciding one (confirm or deny) publishes the room's id (a join: the room
 * asked for; a create: the room made) and only a denied create publishes none (internal/rooms/owner.go), so a second
 * tab learns of a decision only through the room's wake.
 */
export function roomsWakeKeys(id: string | undefined): QueryKey[] {
  if (!id) return [roomsKey];
  return [roomsListKey, roomsClosedKey, roomRequestsKey, roomDetailKey(id), roomMessagesKey(id)];
}

export function useRooms(enabled = true) {
  return useQuery({
    queryKey: roomsListKey,
    enabled,
    queryFn: async ({ signal }): Promise<RoomSummary[]> => (await request<RoomListResponse>("rooms.list", { signal })).rooms ?? [],
  });
}

/** Closed rooms are listed only when asked for (the server's default list leaves them out). */
export function useClosedRooms(enabled: boolean) {
  return useQuery({
    queryKey: roomsClosedKey,
    enabled,
    queryFn: async ({ signal }): Promise<RoomSummary[]> =>
      (await request<RoomListResponse>("rooms.list", { query: { [QueryStatus]: RoomStatusClosed }, signal })).rooms ?? [],
  });
}

/**
 * How often the open room's detail is read again while a turn is queued or running, though the stream is Live. Two of the
 * states it shows are derived from the clock, not from a write: a seat whose machine has not claimed for 45 s reads
 * "daemon not answering", and a turn lapses after 20 minutes. No write, so no `rooms` wake. This is the one timer that
 * runs while the stream is Live (docs/rooms-design.md, "Time-derived states").
 */
export const DERIVED_STATE_REFRESH_MS = 50_000;
const hasLiveTurn = (d: RoomDetailResponse | undefined): boolean => (d?.turns ?? []).some((t) => t.status === "queued" || t.status === "running");

export const roomDetailOptions = (id: string | undefined) => ({
  queryKey: roomDetailKey(id ?? ""),
  enabled: !!id,
  queryFn: ({ signal }: { signal: AbortSignal }) => request<RoomDetailResponse>("rooms.get", { params: { id: id ?? "" }, signal }),
  refetchInterval: (q: { state: { data: RoomDetailResponse | undefined } }) => (hasLiveTurn(q.state.data) ? DERIVED_STATE_REFRESH_MS : (false as const)),
});

export function useRoomDetail(id: string | undefined) {
  return useQuery(roomDetailOptions(id));
}

/** Pending requests (the server's default for the route): joins to a room and proposals for a new one. */
export function useRoomRequests(enabled = true) {
  return useQuery({
    queryKey: roomRequestsKey,
    enabled,
    queryFn: async ({ signal }): Promise<RoomRequestSummary[]> => (await request<RoomRequestListResponse>("rooms.requests", { signal })).requests ?? [],
  });
}

// ---- the transcript ---------------------------------------------------------

/**
 * Everything loaded of one room's transcript: ascending by seq, the newest page first fetched, older pages added when
 * asked for, newer messages added by following `since_seq`. It lives in the query cache under roomMessagesKey, so a
 * wake refetch adds to it and never discards what the reader has paged back to.
 */
export interface Transcript {
  messages: readonly RoomMessageRecord[];
  /** The turns the loaded messages refer to, as of the fetch that brought them (detail.turns is fresher). */
  turns: Readonly<Record<number, RoomTurn>>;
  /** True when the room holds a message older than the first loaded one. */
  hasMoreBefore: boolean;
  /** The room's newest seq as the last answer said (0 for none). */
  lastSeq: number;
}

export const TRANSCRIPT_FIRST_PAGE = RoomMessagesDefaultLimit;
export const TRANSCRIPT_FOLLOW_PAGE = RoomMessagesMaxLimit;

const pageQuery = (limit: number, extra: Record<string, string> = {}): Record<string, string> => ({ [QueryLimit]: String(limit), ...extra });

/** Adds a page to what is loaded: ascending, no seq twice, turns replaced by the newer answer. */
export function mergePage(prev: Transcript | undefined, page: RoomMessagesResponse, older: boolean): Transcript {
  const incoming = page.messages ?? [];
  const turns: Record<number, RoomTurn> = { ...(prev?.turns ?? {}) };
  for (const t of page.turns ?? []) turns[t.id] = t;
  const have = new Set((prev?.messages ?? []).map((m) => m.seq));
  const fresh = incoming.filter((m) => !have.has(m.seq));
  const messages = older ? [...fresh, ...(prev?.messages ?? [])] : [...(prev?.messages ?? []), ...fresh];
  messages.sort((a, b) => a.seq - b.seq);
  return {
    messages,
    turns,
    // Only a page that reaches back (the first page or an older one) says whether more lies before.
    hasMoreBefore: !prev || older ? !!page.has_more_before : prev.hasMoreBefore,
    lastSeq: Math.max(prev?.lastSeq ?? 0, page.last_seq ?? 0, messages.length ? messages[messages.length - 1]!.seq : 0),
  };
}

const tailSeq = (t: Transcript | undefined): number => (t && t.messages.length ? t.messages[t.messages.length - 1]!.seq : 0);

/** Fetches what the transcript lacks: the newest page the first time, afterwards everything above its last seq. */
export async function fetchTranscript(qc: QueryClient, roomId: string, signal?: AbortSignal): Promise<Transcript> {
  const key = roomMessagesKey(roomId);
  const params = { id: roomId };
  const known = qc.getQueryData<Transcript>(key);
  if (!known) {
    const page = await request<RoomMessagesResponse>("rooms.messages", { params, query: pageQuery(TRANSCRIPT_FIRST_PAGE), signal });
    return mergePage(qc.getQueryData<Transcript>(key), page, true);
  }
  const page = await request<RoomMessagesResponse>("rooms.messages", { params, query: pageQuery(TRANSCRIPT_FOLLOW_PAGE, { [QuerySinceSeq]: String(tailSeq(known)) }), signal });
  if ((page.messages ?? []).length >= TRANSCRIPT_FOLLOW_PAGE) {
    // A full page means more than a page arrived while this one was away (a laptop that slept next to a busy room): that
    // is a gap, not something to read to the end. Start again from the newest page; "Load earlier" reaches what lies between.
    const newest = await request<RoomMessagesResponse>("rooms.messages", { params, query: pageQuery(TRANSCRIPT_FIRST_PAGE), signal });
    return mergePage(undefined, newest, true);
  }
  // Merged onto the newest cache, so an older page the reader asked for meanwhile is not lost.
  const result = mergePage(qc.getQueryData<Transcript>(key) ?? known, page, false);
  return result.messages.length === known.messages.length && result.hasMoreBefore === known.hasMoreBefore && result.lastSeq === known.lastSeq ? known : result;
}

/** One older page: the messages below the first loaded one, newest first up to the limit, added in order. */
export async function fetchEarlier(qc: QueryClient, roomId: string): Promise<{ added: number; firstSeq: number | undefined }> {
  const key = roomMessagesKey(roomId);
  const known = qc.getQueryData<Transcript>(key);
  const first = known?.messages[0]?.seq;
  if (!known || first === undefined || !known.hasMoreBefore) return { added: 0, firstSeq: undefined };
  const page = await request<RoomMessagesResponse>("rooms.messages", {
    params: { id: roomId },
    query: pageQuery(TRANSCRIPT_FOLLOW_PAGE, { [QueryBeforeSeq]: String(first) }),
  });
  const got = page.messages ?? [];
  qc.setQueryData<Transcript>(key, (old) => mergePage(old ?? known, page, true));
  return { added: got.length, firstSeq: got.length ? got[0]!.seq : undefined };
}

export function useTranscriptQuery(qc: QueryClient, roomId: string | undefined) {
  return useQuery({
    queryKey: roomMessagesKey(roomId ?? ""),
    enabled: !!roomId,
    queryFn: ({ signal }) => fetchTranscript(qc, roomId ?? "", signal),
  });
}

// ---- owner actions ------------------------------------------------------------

type Body = RoomOwnerRequest;

/**
 * The owner actions, one function each so every call site names its parity row. A write is never optimistic: the
 * caller shows Pending until the refetch it triggers has answered (UI spec H6).
 */
export const ownerActions = {
  create: (body: Required<Pick<Body, "name">> & Pick<Body, "purpose" | "members" | "budget" | "listed">) => request<RoomOwnerResponse>("rooms.owner.create", { body }),
  addMember: (body: Required<Pick<Body, "room" | "seat">>) => request<RoomOwnerResponse>("rooms.owner.add_member", { body }),
  removeMember: (body: Required<Pick<Body, "room" | "seat">>) => request<RoomOwnerResponse>("rooms.owner.remove_member", { body }),
  send: (body: Required<Pick<Body, "room" | "text" | "id">>) => request<RoomOwnerResponse>("rooms.owner.send", { body }),
  forceTurn: (body: Required<Pick<Body, "room" | "seat">>) => request<RoomOwnerResponse>("rooms.owner.force_turn", { body }),
  pause: (body: Required<Pick<Body, "room" | "on">>) => request<RoomOwnerResponse>("rooms.owner.pause", { body }),
  close: (body: Required<Pick<Body, "room">>) => request<RoomOwnerResponse>("rooms.owner.close", { body }),
  mute: (body: Required<Pick<Body, "room" | "seat" | "on">>) => request<RoomOwnerResponse>("rooms.owner.mute", { body }),
  deleteSeat: (body: Required<Pick<Body, "seat">>) => request<RoomOwnerResponse>("rooms.owner.delete_seat", { body }),
  setBudget: (body: Required<Pick<Body, "room" | "budget">>) => request<RoomOwnerResponse>("rooms.owner.set_budget", { body }),
  dismiss: (body: Required<Pick<Body, "room">> & ({ seq: number } | { turn_id: number })) => request<RoomOwnerResponse>("rooms.owner.dismiss", { body }),
  confirmRequest: (body: Required<Pick<Body, "request">>) => request<RoomOwnerResponse>("rooms.owner.confirm_request", { body }),
  denyRequest: (body: Required<Pick<Body, "request">> & Pick<Body, "reason">) => request<RoomOwnerResponse>("rooms.owner.deny_request", { body }),
  // Contract 1.7 (rooms.invites). show_invite is the one place the page reads a start code: on request, never cached.
  // The invite reply's codes are dropped before the mutation cache keeps the reply.
  invite: (body: Required<Pick<Body, "room" | "invites">>) => request<RoomOwnerResponse>("rooms.owner.invite", { body }).then((r) => ({ ...r, invites: undefined })),
  showInvite: (body: Required<Pick<Body, "invite">>) => request<RoomOwnerResponse>("rooms.owner.show_invite", { body }),
  revokeInvite: (body: Required<Pick<Body, "invite">>) => request<RoomOwnerResponse>("rooms.owner.revoke_invite", { body }),
  /** No seat: the owner takes the lead. */
  setLead: (body: Required<Pick<Body, "room">> & Pick<Body, "seat">) => request<RoomOwnerResponse>("rooms.owner.set_lead", { body }),
  // Contract 1.8. A discussion counts only from a person: these are called from a click and nowhere else (no timer, no
  // effect), and like every request they go with the session cookie and no Authorization header (http.ts).
  /** minutes 1..120 starts one or moves the end of the running one; 0 ends it. */
  discuss: (body: Required<Pick<Body, "room" | "minutes">>) => request<RoomOwnerResponse>("rooms.owner.discuss", { body }),
  /** An empty alias clears the shown name. */
  setAlias: (body: Required<Pick<Body, "seat" | "alias">>) => request<RoomOwnerResponse>("rooms.owner.set_alias", { body }),
} as const;
