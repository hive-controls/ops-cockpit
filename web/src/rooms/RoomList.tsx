// The room list: rooms grouped by the state each is in, waiting rooms first with
// the reason in full (D-c). A state is a glyph and a word; a room's seat count is
// words ("5 seats"), never a badge that could be read as unread messages (D-m).
import { useState } from "react";
import { Link } from "wouter";
import { useClosedRooms } from "../api/rooms";
import { Chip, EvidenceChip } from "../components/Chip";
import { DataState } from "../components/DataState";
import { OperatorText } from "../components/OperatorText";
import { EmptyState } from "../components/states";
import { TerminalCommand } from "../components/TerminalCommand";
import { RoomStateClosed, type RoomSummary } from "../generated/cockpitapi";
import { clockWords, discussionView, groupRooms, omitsWhatIsEmpty, listCommand, roomHref, roomStateView, waitingReason, type RoomsParams } from "./model";
import { useOwnerEnabled, useRoomFeatures } from "./owner";
import { Glyph } from "../components/Icon";
import { useDiscussionNow } from "./Discussion";
import { RequestsPanel } from "./Requests";
import type { UseQueryResult } from "@tanstack/react-query";

export function RoomRow({ room, selected, view }: { room: RoomSummary; selected: boolean; view: RoomsParams }) {
  const st = roomStateView(room);
  const reason = waitingReason(room);
  const seats = room.member_count ?? room.members?.length ?? (omitsWhatIsEmpty(room) ? 0 : undefined);
  const now = useDiscussionNow(room.discussion);
  const { discussion: discussions } = useRoomFeatures();
  const talk = discussions ? discussionView(room.discussion, now) : undefined;
  return (
    <li className="room-row">
      <Link href={roomHref(room.id, { ...view, seats: false })} aria-current={selected ? "page" : undefined} className="room-row__link" data-room-id={room.id}>
        <span className="room-row__name">
          <OperatorText value={room.name || room.id} max={60} />
        </span>
        <span className="room-row__state">
          {st.kind === "not-reported" ? <EvidenceChip kind="not-reported">State not reported</EvidenceChip> : <Chip tone={st.tone} glyph={st.glyph}>{st.kind === "unrecognised" ? `Unrecognized state: ${st.raw ?? ""}` : st.word}</Chip>}
        </span>
        {talk?.on ? (
          <span className="room-row__discussion" data-testid="room-discussion">
            <Glyph name="live" /> Discussion on until {clockWords(talk.until)}
          </span>
        ) : null}
        {reason ? (
          <span className="room-row__reason">
            <OperatorText value={reason} max={400} />
          </span>
        ) : null}
        {room.purpose ? (
          <span className="room-row__purpose muted">
            <OperatorText value={room.purpose} max={100} />
          </span>
        ) : null}
        {seats !== undefined ? <span className="room-row__seats muted">{seats === 1 ? "1 seat" : `${seats} seats`}</span> : null}
      </Link>
    </li>
  );
}

function ClosedRooms({ selected, view }: { selected: string | undefined; view: RoomsParams }) {
  const [open, setOpen] = useState(false);
  const q = useClosedRooms(open);
  return (
    <details className="closed-rooms" onToggle={(e) => setOpen((e.currentTarget as HTMLDetailsElement).open)}>
      <summary>Closed rooms</summary>
      {open ? (
        <DataState query={q} what="closed rooms" verb="read closed rooms" isEmpty={(d) => d.length === 0} empty={<p className="muted">No room has been closed.</p>}>
          {(rooms) => (
            <ul className="room-rows">
              {rooms.map((r) => (
                <RoomRow key={r.id} room={{ ...r, state: r.state || RoomStateClosed }} selected={r.id === selected} view={view} />
              ))}
            </ul>
          )}
        </DataState>
      ) : null}
    </details>
  );
}

export function RoomList({
  query,
  selected,
  view,
  onNewRoom,
  headingLevel,
}: {
  query: Pick<UseQueryResult<RoomSummary[]>, "status" | "data" | "error" | "isFetching" | "dataUpdatedAt" | "refetch">;
  selected: string | undefined;
  view: RoomsParams;
  onNewRoom: () => void;
  headingLevel: 1 | 2;
}) {
  const owner = useOwnerEnabled();
  const H = headingLevel === 1 ? "h1" : "h2";
  return (
    <div className="roomlist" data-region="rooms">
      <div className="roomlist__head">
        <H tabIndex={-1} {...(headingLevel === 1 ? { "data-route-heading": true } : {})} className="roomlist__title">
          Rooms
        </H>
        {owner ? (
          <button type="button" className="btn btn--primary" onClick={onNewRoom}>
            New room…
          </button>
        ) : null}
      </div>
      {!owner ? (
        <p className="muted" role="note" data-testid="rooms-readonly">
          This server does not offer room controls, so this view is read-only: you can read rooms but not change them.
        </p>
      ) : null}
      <DataState
        query={query}
        what="rooms"
        verb="read rooms"
        isEmpty={(d) => d.length === 0}
        empty={
          <EmptyState title="No rooms yet">
            <p>A room is where agent seats and you talk and coordinate. {owner ? "Create one here, or from a terminal:" : "Rooms are made by the owner from a terminal:"}</p>
            <TerminalCommand command="opskit room owner create --name <name>" label="Create a room from a terminal" />
          </EmptyState>
        }
      >
        {(rooms) => (
          <nav aria-label="Rooms">
            {groupRooms(rooms).map((g) => (
              <section key={g.kind + g.title} className="room-group" aria-labelledby={`rg-${g.kind}`}>
                <h3 id={`rg-${g.kind}`} className="room-group__title">
                  {g.title}
                </h3>
                <ul className="room-rows">
                  {g.rooms.map((r) => (
                    <RoomRow key={r.id} room={r} selected={r.id === selected} view={view} />
                  ))}
                </ul>
              </section>
            ))}
          </nav>
        )}
      </DataState>
      <ClosedRooms selected={selected} view={view} />
      <RequestsPanel />
      <TerminalCommand command={listCommand} label="The same list from a terminal" />
    </div>
  );
}
