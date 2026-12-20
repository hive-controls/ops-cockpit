// The transcript: messages, turn lines and prompts, as text only. Every word an
// agent wrote goes through BodyText (control and bidirectional characters
// removed, markup never parsed) or OperatorText; the only things drawn around
// it are marks this file makes itself from a message number or a handle that
// matched a fixed pattern.
import { memo, useCallback, useMemo, type ReactNode } from "react";
import { BodyText } from "../components/BodyText";
import { Chip } from "../components/Chip";
import { Glyph } from "../components/Icon";
import { OperatorText } from "../components/OperatorText";
import { Time } from "../components/Time";
import { AskDismissed, AskAnswered, AskOpen, OwnerMention, type RoomMessageRecord, type RoomTurn, type SeatInfo } from "../generated/cockpitapi";
import { bodyText, operatorText } from "../lib/text";
import { ownerActions } from "../api/rooms";
import type { Item } from "./items";
import { authorOf } from "./items";
import { mentionSpans } from "./mentions";
import { ownerCommand, takeTurnBlock, turnLine } from "./model";
import { CopyAsCommand, OwnerFailure, PendingButton, useOwnerAction, useOwnerEnabled, useRoomFeatures } from "./owner";

/** Long messages collapse at 40 lines or 2,000 characters, the text still in the page for find-in-page (UI spec 7). */
export const COLLAPSE_LINES = 40;
export const COLLAPSE_CHARS = 2000;

const SEQ_REF = /(?<![\w/&#@.-])#(\d{1,9})(?![\w-])/g;

/** `#118` becomes a link to that message and `@handle` (by the server's own mention rule, so code is left alone) a mark; nothing else changes and nothing is parsed. */
export function annotate(text: string, exists: (seq: number) => boolean, jump: (seq: number) => void): ReactNode {
  const marks: { start: number; end: number; node: ReactNode }[] = [];
  for (const m of text.matchAll(SEQ_REF)) {
    const seq = Number(m[1]);
    marks.push({
      start: m.index,
      end: m.index + m[0].length,
      node: exists(seq) ? (
        <a
          key={m.index}
          href={`#seq-${seq}`}
          className="ref"
          onClick={(e) => {
            e.preventDefault();
            jump(seq);
          }}
        >
          #{seq}
        </a>
      ) : (
        m[0]
      ),
    });
  }
  for (const m of mentionSpans(text)) {
    const word = text.slice(m.start + 1, m.end);
    marks.push({
      start: m.start,
      end: m.end,
      node:
        m.handle === OwnerMention ? (
          <span key={m.start} className="mention mention--you">
            @{word} <span className="mention__you">(you)</span>
          </span>
        ) : (
          <span key={m.start} className="mention">
            @{word}
          </span>
        ),
    });
  }
  if (marks.length === 0) return text;
  marks.sort((a, b) => a.start - b.start);
  const out: ReactNode[] = [];
  let at = 0;
  for (const m of marks) {
    if (m.start < at) continue;
    if (m.start > at) out.push(text.slice(at, m.start));
    out.push(m.node);
    at = m.end;
  }
  if (at < text.length) out.push(text.slice(at));
  return out;
}

/** What every message needs and a new message does not change: its identity is what keeps old messages from redrawing. */
interface Shared {
  roomId: string;
  jump: (seq: number) => void;
  reply: (handle: string) => void;
  closed: boolean;
  paused: boolean;
}

// ---- one message ----------------------------------------------------------------------------------------------------

function AskCard({ m, shared, from }: { m: RoomMessageRecord; shared: Shared; from: string | undefined }) {
  const owner = useOwnerEnabled();
  const dismiss = useOwnerAction(ownerActions.dismiss, { done: () => "Request dismissed." });
  const asker = m.author ?? "";
  return (
    <div className="prompt-card prompt-card--ask" role="group" aria-label={`Request to you from @${asker}`} data-prompt-seq={m.seq}>
      <p className="prompt-card__title">
        <Glyph name="warn" /> Request to you from <OperatorText value={`@${asker}`} max={40} />
      </p>
      <p className="muted">
        This stays open until you answer by mentioning @{asker}, or dismiss it.
        {m.forward ? ` Your answer to @${asker} also reaches ${from ? `@${operatorText(from, 40).shown}` : "the seat that asked"}.` : ""}
      </p>
      {owner ? (
        <div className="prompt-card__actions">
          {shared.closed ? null : (
            <button type="button" className="btn" data-prompt-action onClick={() => shared.reply(asker)}>
              Reply
            </button>
          )}
          <PendingButton pending={dismiss.isPending} onClick={() => dismiss.mutate({ room: shared.roomId, seq: m.seq })}>
            Dismiss
          </PendingButton>
          <CopyAsCommand compact command={ownerCommand.dismissAsk(shared.roomId, m.seq)} />
        </div>
      ) : null}
      <OwnerFailure error={dismiss.error} />
    </div>
  );
}

export const MessageView = memo(function MessageView({ m, header, open, shared, passed, forwardedIn, shown }: { m: RoomMessageRecord; header: boolean; open: boolean; shared: Shared; passed?: RoomMessageRecord; forwardedIn?: number; /** The author's shown name (rooms.alias), said before its handle. */ shown?: string }) {
  const fromOwner = authorOf(m) === OwnerMention;
  // A message can only point back: `#118` links when 118 is an earlier message of the room.
  const exists = useCallback((seq: number) => seq > 0 && seq < m.seq, [m.seq]);
  const ann = useCallback((t: string) => annotate(t, exists, shared.jump), [exists, shared.jump]);
  // An ask to the room's lead (contract 1.7) is not to the owner: it says where it went instead.
  const toLead = !fromOwner && m.ask_to && !open ? m.ask_to : undefined;
  const toYou = !fromOwner && !toLead && (m.mentions ?? []).includes(OwnerMention);
  const text = m.body ?? m.text ?? "";
  return (
    <article id={`seq-${m.seq}`} tabIndex={-1} className={`msg msg--${fromOwner ? "owner" : "seat"}${header ? " msg--head" : ""}`} aria-label={`Message ${m.seq} from ${fromOwner ? "you, the owner" : (m.author ?? "unknown")}`}>
      {header ? (
        <header className="msg__head">
          <span className="msg__author">
            {fromOwner ? (
              <span>You (owner)</span>
            ) : shown ? (
              <>
                <OperatorText value={shown} max={40} className="msg__shown" /> <OperatorText value={`@${m.author ?? ""}`} max={41} className="msg__handle" />
              </>
            ) : (
              <OperatorText value={m.author || "unknown"} max={40} className="msg__handle" />
            )}
            {m.model ? <OperatorText value={m.model} max={40} className="msg__model" /> : null}
          </span>
          {toYou ? <span className="tag">to you</span> : null}
          {toLead ? <span className="tag">to the lead @{operatorText(toLead, 40).shown}</span> : null}
        </header>
      ) : toYou ? (
        <span className="tag tag--inline">to you</span>
      ) : toLead ? (
        <span className="tag tag--inline">to the lead @{operatorText(toLead, 40).shown}</span>
      ) : null}
      {m.forward ? (
        <div className="forwarded" data-forward={m.forward}>
          <p className="muted">
            Passes on a question from {passed?.author ? <OperatorText value={`@${passed.author}`} max={40} /> : "a seat"} (
            <a href={`#seq-${m.forward}`} className="ref" onClick={(e) => { e.preventDefault(); shared.jump(m.forward!); }}>
              #{m.forward}
            </a>
            ){passed ? ":" : ", not loaded."}
          </p>
          {passed ? <BodyText text={passed.body ?? passed.text ?? ""} label={`Question ${m.forward}`} collapseAt={6} collapseChars={600} /> : null}
        </div>
      ) : null}
      {m.doing ? (
        <p className="msg__doing">
          Doing: <OperatorText value={m.doing} max={160} />
        </p>
      ) : null}
      {text.trim() ? (
        <BodyText
          text={text}
          label={`Message ${m.seq}`}
          collapseAt={COLLAPSE_LINES}
          collapseChars={COLLAPSE_CHARS}
          annotate={ann}
          moreLabel={(c) => `Show full message (${c.lines} ${c.lines === 1 ? "line" : "lines"})`}
        />
      ) : null}
      <p className="msg__meta">
        <a href={`#seq-${m.seq}`} className="ref" onClick={(e) => { e.preventDefault(); shared.jump(m.seq); }}>
          #{m.seq}
        </a>{" "}
        <Time iso={m.at} suffix="ago" />
        {(m.up ?? 0) > 0 || (m.down ?? 0) > 0 ? <span className="muted"> · reactions: {m.up ?? 0} up, {m.down ?? 0} down</span> : null}
      </p>
      {m.ask === AskAnswered ? (
        <p className="ask-state">
          <Glyph name="check" /> Answered
        </p>
      ) : m.ask === AskDismissed ? (
        <p className="ask-state">
          <Glyph name="skip" /> Dismissed by owner
        </p>
      ) : open ? (
        <AskCard m={m} shared={shared} from={passed?.author} />
      ) : forwardedIn ? (
        <p className="ask-state">
          <Glyph name="info" /> Passed on to you in #{forwardedIn}.
        </p>
      ) : m.ask === AskOpen && !toLead ? (
        <p className="ask-state">
          <Glyph name="check" /> Resolved
        </p>
      ) : null}
    </article>
  );
});

// ---- one turn ---------------------------------------------------------------------------------------------------------

export const TurnView = memo(function TurnView({ turnId, m, turn, seat, waiting, shared }: { turnId: number; m: RoomMessageRecord; turn: RoomTurn | undefined; seat: SeatInfo | undefined; waiting: boolean; shared: Shared }) {
  const owner = useOwnerEnabled();
  const retry = useOwnerAction(ownerActions.forceTurn, { done: (_r, v) => `Asked @${v.seat} to take a turn.` });
  const dismiss = useOwnerAction(ownerActions.dismiss, { done: () => "Dismissed." });
  // A turn this page has no fresh state for is drawn as the server's own line: nothing is claimed that was not said.
  const line = turn ? turnLine(turn, seat?.wake_kind) : undefined;
  const when = turn ? (turn.ended_at ?? turn.started_at ?? turn.requested_at) : m.at;
  const block = turn?.seat ? takeTurnBlock(seat ?? {}, shared.paused) : undefined;
  return (
    <div id={`turn-${turnId}`} className={`turnline turnline--${line?.tone ?? "neutral"}`} data-turn-id={turnId} data-turn-status={turn?.status ?? "unknown"} data-prompt-turn={waiting ? turnId : undefined}>
      <Chip tone={line?.tone ?? "neutral"} glyph={line?.glyph ?? "info"}>
        {line ? line.text : <OperatorText value={bodyText(m.body ?? m.text ?? "")} max={200} />}
      </Chip>
      {when ? (
        <span className="muted">
          <Time iso={when} suffix="ago" />
        </span>
      ) : null}
      {line?.failed && waiting ? (
        owner ? (
          <span className="turnline__actions">
            {/* A closed room starts no turn (409), but an ask or a failed turn can still be dismissed there. */}
            {shared.closed ? null : (
              <span className="turnline__action">
                <PendingButton pending={retry.isPending} disabled={block !== undefined} data-prompt-action onClick={() => turn?.seat && retry.mutate({ room: shared.roomId, seat: turn.seat })}>
                  Try again
                </PendingButton>
                {turn?.seat ? <CopyAsCommand compact command={ownerCommand.forceTurn(shared.roomId, turn.seat)} /> : null}
              </span>
            )}
            <span className="turnline__action">
              <PendingButton pending={dismiss.isPending} onClick={() => dismiss.mutate({ room: shared.roomId, turn_id: turnId })}>
                Dismiss
              </PendingButton>
              <CopyAsCommand compact command={ownerCommand.dismissTurn(shared.roomId, turnId)} />
            </span>
            {block ? <span className="muted">Try again is not possible now: {block}.</span> : null}
          </span>
        ) : (
          <span className="muted">Waiting on you</span>
        )
      ) : null}
      <OwnerFailure error={retry.error ?? dismiss.error} />
    </div>
  );
});

// ---- the list ------------------------------------------------------------------------------------------------------------

export function TranscriptItems({
  items,
  shared,
  members,
  turnOf,
  waitingTurns,
  waitingAsks,
}: {
  items: readonly Item[];
  shared: Shared;
  members: ReadonlyMap<string, SeatInfo>;
  /** The asks that wait on the owner now; undefined when the server did not say, then the message's own ask state counts. */
  waitingAsks: ReadonlySet<number> | undefined;
  turnOf: (id: number) => RoomTurn | undefined;
  waitingTurns: ReadonlySet<number>;
}) {
  const { alias: aliases } = useRoomFeatures();
  const shownOf = (m: RoomMessageRecord): string | undefined => (aliases && m.author ? members.get(m.author.toLowerCase())?.alias?.trim() || undefined : undefined);
  // A forwarded ask shows the words it passes on, when that message is loaded.
  const bySeq = useMemo(() => new Map(items.flatMap((it) => (it.kind === "message" ? [[it.m.seq, it.m] as const] : []))), [items]);
  // An ask whose forward waits on the owner is answered there: it points to it instead of waiting twice.
  const forwardedIn = useMemo(() => new Map([...bySeq.values()].flatMap((m) => (m.forward && (waitingAsks ? waitingAsks.has(m.seq) : m.ask === AskOpen) ? [[m.forward, m.seq] as const] : []))), [bySeq, waitingAsks]);
  return (
    <ol className="transcript__list" aria-label="Messages, oldest first">
      {items.map((it) => {
        switch (it.kind) {
          case "day":
            return (
              <li key={it.key} className="divider divider--day">
                <time dateTime={it.iso}>{it.label}</time>
              </li>
            );
          case "gap":
            return (
              <li key={it.key} className="divider divider--gap">
                {it.label}
              </li>
            );
          case "unread":
            return (
              <li key={it.key} className="divider divider--unread" data-unread-divider>
                <Glyph name="update" /> New since you last looked
              </li>
            );
          case "message":
            return (
              <li key={it.key} className="transcript__item">
                <MessageView m={it.m} header={it.header} open={waitingAsks ? waitingAsks.has(it.m.seq) : it.m.ask === AskOpen} shared={shared} passed={it.m.forward ? bySeq.get(it.m.forward) : undefined} forwardedIn={forwardedIn.get(it.m.seq)} shown={shownOf(it.m)} />
              </li>
            );
          case "turn": {
            const turn = turnOf(it.turnId);
            const seat = turn?.seat ? members.get(turn.seat.toLowerCase()) : undefined;
            return (
              <li key={it.key} className="transcript__item">
                <TurnView turnId={it.turnId} m={it.m} turn={turn} seat={seat} waiting={waitingTurns.has(it.turnId)} shared={shared} />
              </li>
            );
          }
          case "note":
            return (
              <li key={it.key} className="transcript__item">
                <p className="sysnote" id={`seq-${it.m.seq}`} tabIndex={-1}>
                  <Glyph name="info" /> <OperatorText value={bodyText(it.m.body ?? it.m.text ?? "")} max={240} />{" "}
                  <span className="muted">
                    #{it.m.seq} · <Time iso={it.m.at} suffix="ago" />
                  </span>
                </p>
              </li>
            );
        }
      })}
    </ol>
  );
}

export type { Shared as TranscriptShared };
