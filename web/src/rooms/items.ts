// What the transcript shows, in order (UI spec section 7, "Transcript
// readability"): messages grouped under one header when one writer posts within
// three minutes, day dividers, "— 2 hr later —" for a long silence, one line
// per turn, and the "New since you last looked" divider. Pure: the component
// renders the list this builds.
import { MessageKindOwner, MessageKindSystem, OwnerMention, type RoomMessageRecord } from "../generated/cockpitapi";
import { formatAge, parseTime } from "../lib/time";
import type { RoomsParams } from "./model";

export const GROUP_WINDOW_MS = 3 * 60_000;
export const GAP_MS = 30 * 60_000;

export type Item =
  | { kind: "day"; key: string; label: string; iso: string }
  | { kind: "gap"; key: string; label: string }
  | { kind: "unread"; key: string }
  | { kind: "message"; key: string; m: RoomMessageRecord; header: boolean }
  | { kind: "turn"; key: string; m: RoomMessageRecord; turnId: number }
  | { kind: "note"; key: string; m: RoomMessageRecord };

/** Who wrote a message, as one comparable string. */
export const authorOf = (m: RoomMessageRecord): string => (m.kind === MessageKindOwner || m.author === OwnerMention ? OwnerMention : (m.author ?? ""));

// An ask to the room's lead (contract 1.7, ask_to set) is not to the owner.
const isOwnerRelated = (m: RoomMessageRecord): boolean => authorOf(m) === OwnerMention || (!m.ask_to && ((m.mentions ?? []).includes(OwnerMention) || !!m.ask));

/** True when the message is a turn line the view shows as a turn (a system line that names a turn). */
export const isTurnLine = (m: RoomMessageRecord): boolean => m.kind === MessageKindSystem && !!m.turn_id;

/**
 * The messages the filters leave in, for the counter "Showing 31 of 212". What waits on the owner (`keep`) stays
 * whatever the filters say: a prompt may not be hidden by a filter.
 */
export function applyView(messages: readonly RoomMessageRecord[], v: RoomsParams, keep: (m: RoomMessageRecord) => boolean = () => false): RoomMessageRecord[] {
  return messages.filter((m) => {
    if (keep(m)) return true;
    if (v.hideTurns && m.kind === MessageKindSystem) return false;
    if (v.ownerOnly && !isOwnerRelated(m)) return false;
    if (v.seat && authorOf(m).toLowerCase() !== v.seat && !(m.mentions ?? []).some((h) => h.toLowerCase() === v.seat)) return false;
    return true;
  });
}

const dayKey = (t: number): string => {
  const d = new Date(t);
  return `${d.getFullYear()}-${d.getMonth()}-${d.getDate()}`;
};

/**
 * A turn line is one item per turn however many system lines name it.
 *
 * @param lastSeen the client-local last-seen seq (never a server cursor): the first message above it gets the
 *   "New since you last looked" divider, when something older than it was seen at all.
 */
export function buildItems(messages: readonly RoomMessageRecord[], lastSeen: number | undefined): Item[] {
  const out: Item[] = [];
  const turnShown = new Set<number>();
  let prevTime: number | null = null;
  let prevAuthor: string | null = null;
  let prevDay = "";
  let dividerDone = lastSeen === undefined || lastSeen <= 0;
  for (const m of messages) {
    const t = parseTime(m.at);
    if (t !== null) {
      const day = dayKey(t);
      if (day !== prevDay) {
        out.push({ kind: "day", key: `day-${day}-${m.seq}`, label: new Intl.DateTimeFormat(undefined, { weekday: "short", day: "numeric", month: "short", year: "numeric" }).format(t), iso: m.at as string });
        prevDay = day;
        prevAuthor = null;
      } else if (prevTime !== null && t - prevTime > GAP_MS) {
        out.push({ kind: "gap", key: `gap-${m.seq}`, label: `— ${formatAge(t - prevTime)} later —` });
        prevAuthor = null;
      }
    }
    if (!dividerDone && m.seq > (lastSeen ?? 0)) {
      out.push({ kind: "unread", key: `unread-${m.seq}` });
      dividerDone = true;
      prevAuthor = null;
    }
    if (isTurnLine(m)) {
      const id = m.turn_id as number;
      if (!turnShown.has(id)) {
        turnShown.add(id);
        out.push({ kind: "turn", key: `turn-${id}`, m, turnId: id });
      } else out.push({ kind: "note", key: `note-${m.seq}`, m });
      prevAuthor = null;
    } else if (m.kind === MessageKindSystem) {
      out.push({ kind: "note", key: `note-${m.seq}`, m });
      prevAuthor = null;
    } else {
      const a = authorOf(m);
      const header = !(prevAuthor === a && prevTime !== null && t !== null && t - prevTime <= GROUP_WINDOW_MS);
      out.push({ kind: "message", key: `msg-${m.seq}`, m, header });
      prevAuthor = a;
    }
    if (t !== null) prevTime = t;
  }
  return out;
}

/** Counts of what a filtered view shows: "Showing 31 of 212". */
export const showingLine = (shown: number, loaded: number): string => `Showing ${shown} of ${loaded} loaded`;
