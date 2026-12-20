// Rooms (UI spec section 7): read, steer and moderate the shared transcripts in
// which agent seats coordinate. One page serves /rooms and /rooms/:id; its state
// (open room, seats panel, filters) is in the address. Three columns on a wide
// screen (rooms, conversation, seats), the seats as a slide-over on a tablet and
// three tabs on a phone. What agents wrote is rendered only as text; the page
// reads with GETs alone, and its writes are the owner actions, offered only when
// the server advertises `rooms.owner`.
import { useEffect, useMemo, useRef, useState } from "react";
import { Link, useLocation, useSearch } from "wouter";
import { ApiError } from "../api/http";
import { useRoomDetail, useRooms } from "../api/rooms";
import { DataState } from "../components/DataState";
import { Glyph } from "../components/Icon";
import { LoadingState } from "../components/states";
import { NewRoomDialog } from "../rooms/dialogs";
import { groupRooms, parseRoomsParams, roomHref, roomStateView, roomsHref } from "../rooms/model";
import { InvitesContext, OwnerContext, RoomFeaturesContext, type RoomFeatures } from "../rooms/owner";
import { useNodes } from "../api/nodes";
import { RoomList } from "../rooms/RoomList";
import { RoomBody, type RoomBodyHandle } from "../rooms/RoomPage";
import { Roster } from "../rooms/Roster";
import { useRoomsShortcuts } from "../rooms/shortcuts";

function MissingRoom({ id }: { id: string }) {
  return (
    <section className="state" aria-labelledby="room-missing">
      <h1 id="room-missing" tabIndex={-1} data-route-heading>
        Room not found
      </h1>
      <p role="status">
        <Glyph name="info" /> There is no room <code>{id}</code> on this server. It may have been mistyped.
      </p>
      <p>
        <Link href={roomsHref}>Back to the rooms</Link>
      </p>
    </section>
  );
}

function Placeholder() {
  return (
    <section className="state state--empty rooms__placeholder" aria-label="No room open">
      <h2 tabIndex={-1} data-route-heading className="state__title">
        Choose a room
      </h2>
      <p>Pick a room on the left to read it. A room that waits on you is at the top.</p>
    </section>
  );
}

export function RoomsView({
  roomId,
  ownerOffered,
  invitesOffered = false,
  allOffered = false,
  aliasOffered = false,
  discussionOffered = false,
  fleetOffered = false,
}: {
  roomId?: string;
  ownerOffered: boolean;
  invitesOffered?: boolean;
  /** Contract 1.8: the owner's @all, shown names and timed discussions (each off: the screen as before). */
  allOffered?: boolean;
  aliasOffered?: boolean;
  discussionOffered?: boolean;
  fleetOffered?: boolean;
}) {
  const features = useMemo<RoomFeatures>(() => ({ all: allOffered, alias: aliasOffered, discussion: discussionOffered }), [allOffered, aliasOffered, discussionOffered]);
  const search = useSearch();
  const view = useMemo(() => parseRoomsParams(search), [search]);
  const [, navigate] = useLocation();
  const rooms = useRooms();
  const detail = useRoomDetail(roomId);
  const [newRoom, setNewRoom] = useState(false);
  const body = useRef<RoomBodyHandle>(null);

  const ordered = useMemo(() => groupRooms(rooms.data ?? []).flatMap((g) => g.rooms), [rooms.data]);
  const waiting = useMemo(() => groupRooms(rooms.data ?? []).filter((g) => g.kind === "waiting").flatMap((g) => g.rooms), [rooms.data]);
  const known = useMemo(() => [...new Set((rooms.data ?? []).flatMap((r) => (r.members ?? []).map((m) => m.handle)))].sort(), [rooms.data]);
  const inRoom = useMemo(() => new Set((detail.data?.members ?? detail.data?.room.members ?? []).map((m) => m.handle)), [detail.data]);
  const candidates = useMemo(() => known.filter((h) => !inRoom.has(h)), [known, inRoom]);
  // The machines an invite can name: those of the seats in any room, and the fleet's when the server has one.
  const nodes = useNodes(invitesOffered && fleetOffered && !!roomId);
  const machines = useMemo(
    () => [...new Set([...(rooms.data ?? []).flatMap((r) => (r.members ?? []).map((m) => m.machine_id ?? "")), ...(nodes.data ?? []).map((n) => n.machine_id)].filter(Boolean))].sort(),
    [rooms.data, nodes.data],
  );

  // On a phone the seats are a page of their own: turning to it starts at its top, not wherever the transcript was.
  const seatsOn = !!roomId && view.seats;
  useEffect(() => {
    if (window.matchMedia?.("(max-width: 900px)").matches) window.scrollTo(0, 0);
  }, [seatsOn]);

  const goRoom = (id: string | undefined) => id && navigate(roomHref(id, { ...view, seats: false }));
  const at = ordered.findIndex((r) => r.id === roomId);
  const regions = () => Array.from(document.querySelectorAll<HTMLElement>("[data-region]")).filter((el) => el.getClientRects().length > 0);
  useRoomsShortcuts({
    composer: () => body.current?.composer.current?.focus(),
    briefing: () => body.current?.briefing(),
    seats: () => roomId && navigate(roomHref(roomId, { ...view, seats: !view.seats })),
    prompt: (d) => body.current?.nextPrompt(d),
    answer: () => body.current?.answerFirst(),
    waiting: () => {
      if (waiting.length === 0) return;
      const i = waiting.findIndex((r) => r.id === roomId);
      goRoom(waiting[(i + 1) % waiting.length]!.id);
    },
    step: (d) => {
      if (ordered.length === 0) return;
      goRoom(ordered[at < 0 ? (d > 0 ? 0 : ordered.length - 1) : (at + d + ordered.length) % ordered.length]!.id);
    },
    open: (n) => goRoom(ordered[n - 1]?.id),
    region: (d) => {
      const rs = regions();
      if (rs.length === 0) return;
      const cur = rs.findIndex((r) => r.contains(document.activeElement));
      const next = rs[(cur < 0 ? (d > 0 ? 0 : rs.length - 1) : cur + d + rs.length) % rs.length]!;
      (next.matches("[tabindex]") ? next : (next.querySelector<HTMLElement>("h1, h2, textarea, button, a") ?? next)).focus();
    },
  });

  const missing = detail.error instanceof ApiError && detail.error.status === 404;
  const seatsOpen = !!roomId && view.seats;

  return (
    <OwnerContext.Provider value={ownerOffered}>
      <InvitesContext.Provider value={invitesOffered}>
      <RoomFeaturesContext.Provider value={features}>
      <section className="view rooms" aria-label="Rooms" data-has-room={roomId ? "yes" : "no"} data-seats={seatsOpen ? "open" : "closed"}>
        {roomId ? (
          <nav className="rooms__tabs" aria-label="Rooms sections">
            <ul>
              <li>
                <Link href={roomsHref}>Rooms</Link>
              </li>
              <li>
                <Link href={roomHref(roomId, { ...view, seats: false })} aria-current={!view.seats ? "page" : undefined}>
                  Room
                </Link>
              </li>
              <li>
                <Link href={roomHref(roomId, { ...view, seats: true })} aria-current={view.seats ? "page" : undefined}>
                  Seats
                </Link>
              </li>
            </ul>
          </nav>
        ) : null}
        <div className="rooms__grid">
          <aside className="rooms__list" aria-label="Room list">
            <RoomList query={rooms} selected={roomId} view={view} onNewRoom={() => setNewRoom(true)} headingLevel={roomId ? 2 : 1} />
          </aside>
          <div className="rooms__main">
            {!roomId ? (
              <Placeholder />
            ) : missing ? (
              <MissingRoom id={roomId} />
            ) : (
              <DataState query={detail} what="the room" verb="read this room">
                {(d) => <RoomBody key={roomId} id={roomId} detail={d} view={view} controlRef={body} />}
              </DataState>
            )}
          </div>
          {roomId ? (
            <aside className="rooms__seats" aria-label="Seats">
              {detail.data ? (
                <Roster
                  key={roomId}
                  roomId={roomId}
                  roomName={detail.data.room.name || roomId}
                  seats={detail.data.members ?? detail.data.room.members ?? []}
                  stateReported={(detail.data.members ?? []).some((s) => !!s.state)}
                  closed={roomStateView(detail.data.room).kind === "closed"}
                  paused={roomStateView(detail.data.room).kind === "paused"}
                  candidates={candidates}
                  lead={detail.data.room.lead}
                  invites={detail.data.invites ?? []}
                  machines={machines}
                  onClosePanel={() => navigate(roomHref(roomId, { ...view, seats: false }))}
                />
              ) : detail.isPending ? (
                <LoadingState what="the seats" />
              ) : (
                <p className="muted">Seats show when the room has loaded.</p>
              )}
            </aside>
          ) : null}
        </div>
        {newRoom ? <NewRoomDialog knownSeats={known} onClose={() => setNewRoom(false)} onCreated={(id) => { setNewRoom(false); navigate(roomHref(id)); }} /> : null}
      </section>
      </RoomFeaturesContext.Provider>
      </InvitesContext.Provider>
    </OwnerContext.Provider>
  );
}
