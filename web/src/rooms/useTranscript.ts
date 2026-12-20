// The transcript of one room as the page uses it: what is loaded, what it shows
// after the filters, where the reader is, and what to do when more arrives.
//
// Reading position is kept (UI spec 7): paging back keeps what the reader was
// looking at in place, a live message scrolls into view only when the reader
// was already at the bottom, and otherwise a count says how many are waiting.
// The announcement of new messages is one polite line with a count, never text.
import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";
import { useQueryClient } from "@tanstack/react-query";
import { fetchEarlier, roomMessagesKey, useTranscriptQuery, type Transcript } from "../api/rooms";
import { useAnnounce } from "../components/LiveRegion";
import { MessageKindSeat, PromptAsk, PromptFailed, type RoomDetailResponse, type RoomMessageRecord, type RoomTurn } from "../generated/cockpitapi";
import { getRoomSeen, setRoomSeen } from "../lib/prefs";
import { applyView, buildItems, isTurnLine, type Item } from "./items";
import { omitsWhatIsEmpty, type RoomsParams } from "./model";

const NO_MESSAGES: readonly RoomMessageRecord[] = [];
const BOTTOM_SLOP_PX = 120;
const ANNOUNCE_DEBOUNCE_MS = 1500;
/** How many older pages a jump to a message may load: a link to a very old message does not read a whole room. */
export const JUMP_MAX_PAGES = 5;

const distanceFromBottom = (): number => document.documentElement.scrollHeight - (window.scrollY + window.innerHeight);
const scrollToBottom = (): void => window.scrollTo({ top: document.documentElement.scrollHeight });

export interface TranscriptApi {
  query: ReturnType<typeof useTranscriptQuery>;
  /** Everything loaded, ascending. */
  messages: readonly RoomMessageRecord[];
  /** What the filters leave, as display items. */
  items: Item[];
  shown: number;
  hasMoreBefore: boolean;
  /** The seqs of the asks that wait on the owner now (the room's say), or undefined when the server sent no prompts. */
  waitingAsks: ReadonlySet<number> | undefined;
  /** The failed turns that wait on the owner now. */
  waitingTurns: ReadonlySet<number>;
  loadingEarlier: boolean;
  earlierError: unknown;
  loadEarlier: () => Promise<void>;
  /** The seq a jump could not reach within JUMP_MAX_PAGES (it is older than what was loaded), until the next jump or page. */
  notLoaded: number | undefined;
  /** Messages that arrived while the reader was away from the bottom. */
  unseen: number;
  jumpLatest: () => void;
  /** The seq of the first message the owner has not looked at (client-local), when it is loaded. */
  firstUnreadSeq: number | undefined;
  /** The turn as the page should draw it: the detail's (fresh) turn, or an ended one the messages carried. */
  turnOf: (id: number) => RoomTurn | undefined;
  seqOfTurn: (id: number) => number | undefined;
  /** Loads older pages until a seq is on screen, then scrolls to it and focuses it. */
  jumpToSeq: (seq: number) => Promise<boolean>;
  jumpToFirstUnread: () => void;
}

export function useTranscript(roomId: string, detail: RoomDetailResponse | undefined, view: RoomsParams): TranscriptApi {
  const qc = useQueryClient();
  const announce = useAnnounce();
  const query = useTranscriptQuery(qc, roomId);
  const data = query.data;
  const messages = data?.messages ?? NO_MESSAGES;

  // Where the owner last looked, read once when the room opens; the divider stays where it was for this visit.
  const [seenAtOpen] = useState(() => getRoomSeen(roomId));

  const turnsFresh = useMemo(() => new Map((detail?.turns ?? []).map((t) => [t.id, t])), [detail?.turns]);
  const turnOf = useCallback(
    (id: number): RoomTurn | undefined => {
      const fresh = turnsFresh.get(id);
      if (fresh) return fresh;
      const old = data?.turns[id];
      // A turn the detail no longer lists has ended; one the messages caught while it was still going has not been
      // heard of since, so the page does not claim a state for it.
      return old && old.status !== "queued" && old.status !== "running" ? old : undefined;
    },
    [turnsFresh, data?.turns],
  );
  const seqOfTurnMap = useMemo(() => {
    const m = new Map<number, number>();
    for (const x of messages) if (isTurnLine(x) && !m.has(x.turn_id as number)) m.set(x.turn_id as number, x.seq);
    return m;
  }, [messages]);
  const seqOfTurn = useCallback((id: number) => seqOfTurnMap.get(id), [seqOfTurnMap]);

  // What waits on the owner stays visible whatever the filters hide.
  const waiting = useMemo(() => {
    const asks = new Set<number>();
    const turns = new Set<number>();
    for (const p of detail?.prompts ?? []) {
      if (p.kind === PromptAsk && p.seq) asks.add(p.seq);
      if (p.kind === PromptFailed && p.turn_id) turns.add(p.turn_id);
    }
    return { asks, turns };
  }, [detail?.prompts]);
  const filtered = useMemo(() => applyView(messages, view, (m) => waiting.asks.has(m.seq) || (!!m.turn_id && waiting.turns.has(m.turn_id))), [messages, view, waiting]);
  const items = useMemo(() => buildItems(filtered, seenAtOpen), [filtered, seenAtOpen]);
  const firstUnreadSeq = useMemo(() => (seenAtOpen === undefined ? undefined : messages.find((m) => m.seq > seenAtOpen)?.seq), [messages, seenAtOpen]);

  // ---- paging back --------------------------------------------------------------------------------------------------
  const [earlier, setEarlier] = useState<{ loading: boolean; error: unknown }>({ loading: false, error: undefined });
  const loading = useRef(false);
  // The reader's line: the first message on screen and where it was. While older messages are added above it (and
  // their off-screen estimates turn into real heights) the page is moved back so that line does not move.
  const pin = useRef<{ id: string; top: number; until: number; focusSeq: number | undefined; lastY: number } | null>(null);
  const restorePin = useCallback(() => {
    const p = pin.current;
    if (!p) return;
    if (performance.now() > p.until) {
      pin.current = null;
      return;
    }
    const el = document.getElementById(p.id);
    if (!el) return;
    const delta = el.getBoundingClientRect().top - p.top;
    if (Math.abs(delta) > 1) window.scrollBy(0, delta);
    p.lastY = window.scrollY;
  }, []);
  const loadEarlier = useCallback(async () => {
    if (loading.current) return;
    loading.current = true;
    setEarlier({ loading: true, error: undefined });
    const onScreen = Array.from(document.querySelectorAll<HTMLElement>("[id^='seq-']")).find((e) => e.getBoundingClientRect().bottom > 0);
    const line = onScreen ? { id: onScreen.id, top: onScreen.getBoundingClientRect().top } : null;
    try {
      const r = await fetchEarlier(qc, roomId);
      if (line) pin.current = { ...line, until: performance.now() + 1000, focusSeq: r.firstSeq, lastY: window.scrollY };
      announce(r.added > 0 ? `Loaded ${r.added} earlier ${r.added === 1 ? "message" : "messages"}.` : "No earlier messages.");
      setEarlier({ loading: false, error: undefined });
    } catch (e) {
      setEarlier({ loading: false, error: e });
    } finally {
      loading.current = false;
    }
  }, [qc, roomId, announce]);

  const firstSeq = messages[0]?.seq;
  useLayoutEffect(() => {
    const p = pin.current;
    if (!p) return;
    restorePin();
    if (p.focusSeq !== undefined) document.getElementById(`seq-${p.focusSeq}`)?.focus({ preventScroll: true });
  }, [firstSeq, restorePin]);
  // The reader moving the page ends the pin: it never fights a hand.
  useEffect(() => {
    const end = () => {
      pin.current = null;
    };
    const events = ["wheel", "touchmove", "keydown", "pointerdown"] as const;
    events.forEach((e) => window.addEventListener(e, end, { passive: true }));
    return () => events.forEach((e) => window.removeEventListener(e, end));
  }, []);

  // ---- following ----------------------------------------------------------------------------------------------------
  const tail = messages.length ? messages[messages.length - 1]!.seq : 0;
  const prevTail = useRef<number | null>(null);
  const atBottom = useRef(true);
  const [unseen, setUnseen] = useState(0);
  const newOthers = useRef(0);
  const announceTimer = useRef<ReturnType<typeof setTimeout> | undefined>(undefined);
  const wantFocus = useRef<number | null>(null);

  const dividerSeq = firstUnreadSeq;
  useLayoutEffect(() => {
    if (!data) return;
    if (prevTail.current === null) {
      // The first look at this room: at the first message not yet seen, else at the latest.
      prevTail.current = tail;
      const divider = dividerSeq !== undefined ? document.querySelector<HTMLElement>("[data-unread-divider]") : null;
      if (divider) {
        divider.scrollIntoView?.({ block: "start" });
        atBottom.current = false;
      } else {
        scrollToBottom();
        atBottom.current = true;
      }
      return;
    }
    if (tail > prevTail.current) {
      const added = messages.filter((m) => m.seq > (prevTail.current ?? 0));
      const others = added.filter((m) => m.kind === MessageKindSeat).length;
      if (atBottom.current) {
        pin.current = null; // following the room is the reader's intent now
        scrollToBottom();
      } else setUnseen((n) => n + added.length);
      if (others > 0) {
        newOthers.current += others;
        clearTimeout(announceTimer.current);
        announceTimer.current = setTimeout(() => {
          const n = newOthers.current;
          newOthers.current = 0;
          announce(n === 1 ? "1 new message" : `${n} new messages`);
        }, ANNOUNCE_DEBOUNCE_MS);
      }
    }
    prevTail.current = tail;
    // eslint-disable-next-line react-hooks/exhaustive-deps -- only a new last message is an arrival
  }, [data !== undefined, tail]);
  useEffect(() => () => clearTimeout(announceTimer.current), []);

  useEffect(() => {
    const seen = () => {
      if (tail > 0 && distanceFromBottom() < BOTTOM_SLOP_PX) setRoomSeen(roomId, tail);
    };
    const onScroll = () => {
      // A scroll that is not the pin's own correction is the reader's: the pin lets go.
      if (pin.current && Math.abs(window.scrollY - pin.current.lastY) > 3) pin.current = null;
      atBottom.current = distanceFromBottom() < BOTTOM_SLOP_PX;
      if (atBottom.current) {
        setUnseen((n) => (n === 0 ? n : 0));
        seen();
      }
    };
    const onHide = () => {
      if (document.visibilityState === "hidden") seen();
    };
    window.addEventListener("scroll", onScroll, { passive: true });
    document.addEventListener("visibilitychange", onHide);
    onScroll();
    return () => {
      seen();
      window.removeEventListener("scroll", onScroll);
      document.removeEventListener("visibilitychange", onHide);
    };
  }, [roomId, tail]);

  // Off-screen messages are drawn with an estimated height (content-visibility) and take their real one as they come
  // near; a reader at the bottom stays at the bottom while that settles.
  useEffect(() => {
    if (typeof ResizeObserver === "undefined") return;
    const ro = new ResizeObserver(() => {
      if (pin.current) restorePin();
      else if (atBottom.current) scrollToBottom();
    });
    ro.observe(document.body);
    return () => ro.disconnect();
  }, [restorePin]);

  const jumpLatest = useCallback(() => {
    pin.current = null;
    scrollToBottom();
    atBottom.current = true;
    setUnseen(0);
  }, []);

  // A jump that needed older pages finishes once they are rendered.
  useLayoutEffect(() => {
    const seq = wantFocus.current;
    if (seq === null) return;
    const el = document.getElementById(`seq-${seq}`);
    if (!el) return;
    wantFocus.current = null;
    el.scrollIntoView?.({ block: "center" });
    el.focus({ preventScroll: true });
  });

  const [, rerender] = useState(0);
  const [notLoaded, setNotLoaded] = useState<number | undefined>(undefined);
  // A jump stops when the room is left (this hook is gone) rather than going on loading pages of a room nobody is in.
  const here = useRef(true);
  useEffect(() => {
    here.current = true;
    return () => {
      here.current = false;
    };
  }, [roomId]);
  const jumpToSeq = useCallback(
    async (seq: number): Promise<boolean> => {
      setNotLoaded(undefined);
      // Older pages one at a time, a few at most, until the message is loaded.
      for (let i = 0; i < JUMP_MAX_PAGES && here.current; i++) {
        const cur = qc.getQueryData<Transcript>(roomMessagesKey(roomId));
        const first = cur?.messages[0]?.seq;
        if (first === undefined || first <= seq || !cur?.hasMoreBefore) break;
        try {
          if ((await fetchEarlier(qc, roomId)).added === 0) break;
        } catch (e) {
          setEarlier({ loading: false, error: e });
          return false;
        }
      }
      if (!here.current) return false;
      const loaded = qc.getQueryData<Transcript>(roomMessagesKey(roomId))?.messages.some((m) => m.seq === seq) ?? false;
      if (!loaded) {
        setNotLoaded(seq);
        announce(`#${seq} is not loaded. Load earlier messages to reach it.`);
        return false;
      }
      wantFocus.current = seq;
      rerender((n) => n + 1); // the layout effect above looks for the element once it is drawn
      return true;
    },
    [qc, roomId, announce],
  );

  const jumpToFirstUnread = useCallback(() => {
    if (firstUnreadSeq === undefined) return;
    const el = document.querySelector<HTMLElement>("[data-unread-divider]");
    el?.scrollIntoView?.({ block: "start" });
  }, [firstUnreadSeq]);

  return {
    query,
    messages,
    items,
    shown: filtered.length,
    hasMoreBefore: data?.hasMoreBefore ?? false,
    // No prompts is "none wait" on a server that omits what is empty; only an older server leaves the message's own ask state to say.
    waitingAsks: detail?.prompts || omitsWhatIsEmpty(detail?.room) ? waiting.asks : undefined,
    waitingTurns: waiting.turns,
    loadingEarlier: earlier.loading,
    earlierError: earlier.error,
    loadEarlier,
    notLoaded,
    unseen,
    jumpLatest,
    firstUnreadSeq,
    turnOf,
    seqOfTurn,
    jumpToSeq,
    jumpToFirstUnread,
  };
}
