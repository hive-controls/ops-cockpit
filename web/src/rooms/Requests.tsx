// Requests to the owner: a seat asking to join a room, or proposing a new one.
// Approve and Decline act only when the server offers room controls; the note a
// seat wrote is agent text, shown as text.
import { useState } from "react";
import { ownerActions, useRoomRequests, useRooms } from "../api/rooms";
import type { RoomRequestSummary } from "../generated/cockpitapi";
import { BodyText } from "../components/BodyText";
import { Chip } from "../components/Chip";
import { DataState } from "../components/DataState";
import { OperatorText } from "../components/OperatorText";
import { Time } from "../components/Time";
import { RequestKindCreate, RequestKindInvite, RequestKindJoin, RequestStatusPending } from "../generated/cockpitapi";
import { ApproveCreateDialog, DenyRequestDialog } from "./dialogs";
import { ownerCommand } from "./model";
import { CopyAsCommand, OwnerFailure, PendingButton, useOwnerAction, useOwnerEnabled } from "./owner";

function describeRequest(r: RoomRequestSummary): string {
  const seat = r.seat ? `@${r.seat}` : "A seat";
  if (r.kind === RequestKindJoin) return `${seat} asks to join ${r.room_name || r.room || "a room"}`;
  if (r.kind === RequestKindCreate) return `${seat} proposes a new room${r.name ? `: ${r.name}` : ""}`;
  if (r.kind === RequestKindInvite) return `${seat} asks to invite new agents to ${r.room_name || r.room || "a room"}`;
  return `${seat} sent a request this app does not know (${r.kind})`;
}

/** The approval of one request; it outlives the request's row, so a request decided elsewhere can say so. */
function ApproveRequest({ r, decided, onClose }: { r: RoomRequestSummary; decided: boolean; onClose: () => void }) {
  const invites = r.invites ?? [];
  const who = r.seat ? `@${r.seat}` : "A seat";
  // An invite request's room as the list shows it: its seats and its lead, for the approval.
  const rooms = useRooms(r.kind === RequestKindInvite).data;
  const room = rooms?.find((x) => x.id === r.room);
  return r.kind === RequestKindInvite ? (
    <ApproveCreateDialog kind="invite" request={r.id} who={who} name={r.room_name || r.room || ""} purpose={undefined} members={room?.members?.map((m) => m.handle)} invites={invites} lead={room ? (room.lead ?? null) : undefined} decided={decided} onClose={onClose} />
  ) : (
    <ApproveCreateDialog request={r.id} who={who} name={r.name ?? ""} purpose={r.purpose} members={r.members} invites={invites} decided={decided} onClose={onClose} />
  );
}

function RequestRow({ r, onApprove }: { r: RoomRequestSummary; onApprove: () => void }) {
  const owner = useOwnerEnabled();
  const [declining, setDeclining] = useState(false);
  const approve = useOwnerAction(ownerActions.confirmRequest, { done: () => "Request approved." });
  const pending = r.status === RequestStatusPending;
  const invites = r.invites ?? [];
  return (
    <li className="request" data-request={r.id}>
      <p className="request__title">
        <OperatorText value={describeRequest(r)} max={160} />
      </p>
      <p className="muted">
        {r.created_at ? <Time iso={r.created_at} suffix="ago" /> : null}
        {!pending ? (
          <>
            {" "}
            <Chip tone="neutral" glyph="info">
              {r.status}
            </Chip>
          </>
        ) : null}
      </p>
      {r.kind === RequestKindCreate ? (
        <p className="muted request__proposal">
          {r.purpose === undefined ? "The server did not report its purpose." : r.purpose.trim() ? <>Purpose: <OperatorText value={r.purpose} max={300} /></> : "No purpose given."}
          <br />
          {r.members === undefined ? "The server did not report which seats it proposes." : r.members.length === 0 ? "Proposes no other seats." : <>Proposes: <OperatorText value={r.members.map((h) => `@${h}`).join(", ")} max={300} /></>}
        </p>
      ) : null}
      {invites.length > 0 ? (
        <p className="muted request__proposal">
          Invites: <OperatorText value={invites.map((i) => `@${i.seat}${i.auto_start ? " (opskit starts it)" : ""}`).join(", ")} max={300} />
        </p>
      ) : null}
      {r.note?.trim() ? <BodyText text={r.note} label="Note from the seat" collapseAt={6} collapseChars={600} /> : null}
      {owner && pending ? (
        <div className="request__actions">
          {r.kind === RequestKindCreate || r.kind === RequestKindInvite ? (
            <button type="button" className="btn" onClick={onApprove}>
              Approve…
            </button>
          ) : (
            <PendingButton pending={approve.isPending} onClick={() => approve.mutate({ request: r.id })}>
              Approve
            </PendingButton>
          )}
          <button type="button" className="btn" onClick={() => setDeclining(true)}>
            Decline…
          </button>
          {/* The kit's confirm-request refuses a start by opskit; the dialog says so. */}
          {invites.some((i) => i.auto_start) ? null : <CopyAsCommand compact command={ownerCommand.confirmRequest(r.id)} />}
        </div>
      ) : null}
      <OwnerFailure error={approve.error} />
      {declining ? <DenyRequestDialog request={r.id} who={describeRequest(r)} onClose={() => setDeclining(false)} /> : null}
    </li>
  );
}

export function RequestsPanel() {
  const owner = useOwnerEnabled();
  const q = useRoomRequests();
  const rows = q.data ?? [];
  const [approving, setApproving] = useState<RoomRequestSummary | null>(null);
  const live = approving ? rows.find((x) => x.id === approving.id) : undefined;
  return (
    <section className="requests" aria-labelledby="requests-title" data-owner-region>
      <h2 id="requests-title" className="requests__title" tabIndex={-1} data-owner-home>
        Requests to you{q.data ? ` (${rows.length})` : ""}
      </h2>
      <DataState query={q} what="requests" verb="read requests" isEmpty={(d) => d.length === 0} empty={<p className="muted">No seat is waiting for a yes or no.</p>}>
        {() => (
          <>
            {!owner ? <p className="muted">Approving or declining needs room controls, which this server does not offer.</p> : null}
            <ul className="requests__list">
              {rows.map((r) => (
                <RequestRow key={r.id} r={r} onApprove={() => setApproving(r)} />
              ))}
            </ul>
          </>
        )}
      </DataState>
      {approving ? <ApproveRequest r={live ?? approving} decided={q.data !== undefined && live?.status !== RequestStatusPending} onClose={() => setApproving(null)} /> : null}
    </section>
  );
}
