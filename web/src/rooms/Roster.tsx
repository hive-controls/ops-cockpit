// The roster: the room's seats, sorted working, waking, unreachable, idle,
// empty, muted (D-g), each with its state as a glyph and a word. A seat with no
// state from the server says "State not reported"; it is never drawn idle.
// The owner's controls for a seat sit behind Manage, each with the same action
// as a terminal command.
import { useId, useState } from "react";
import { useQueryClient } from "@tanstack/react-query";
import { ownerActions, roomsKey } from "../api/rooms";
import { Chip, EvidenceChip } from "../components/Chip";
import { Glyph } from "../components/Icon";
import { OperatorText } from "../components/OperatorText";
import { TerminalCommand } from "../components/TerminalCommand";
import { DateTime, Time } from "../components/Time";
import { InviteOpen, InvitePending, StartFailed, SeatStateMuted, SeatStateWorking, type RoomInvite, type SeatInfo } from "../generated/cockpitapi";
import { parseTime } from "../lib/time";
import { useCopy } from "../components/CopyButton";
import { Dialog } from "../components/Dialog";
import { AddSeatDialog, DeleteSeatDialog, InviteDialog } from "./dialogs";
import { isHandle } from "./mentions";
import { ownerCommand, readCommand, seatName, seatStateView, sortSeats, startLine, startStateWords, stateDetailWords, takeTurnBlock } from "./model";
import { CopyAsCommand, OwnerFailure, PendingButton, TwoStepButton, useInvitesEnabled, useOwnerAction, useOwnerEnabled, useRoomFeatures } from "./owner";

/** "14:30" in the reader's locale, from the server's UTC stamp. */
function ClockOf({ iso }: { iso: string }) {
  const t = parseTime(iso);
  if (t === null) return <span>unknown</span>;
  return <time dateTime={iso}>{new Intl.DateTimeFormat(undefined, { hour: "2-digit", minute: "2-digit" }).format(t)}</time>;
}

/**
 * The owner sets or clears the name others see for a seat (contract 1.8, set_alias). The handle never changes and stays
 * the only name that wakes the seat. The name must have a handle's form; the server judges the rest (a reserved name is
 * 400, one that passes for another seat's handle or is taken is 409) and its words are shown as they come.
 */
function ShownName({ seat }: { seat: SeatInfo }) {
  const id = useId();
  const current = seat.alias?.trim() ?? "";
  const [value, setValue] = useState(current);
  const set = useOwnerAction(ownerActions.setAlias, { done: (_r, v) => (v.alias ? `@${seat.handle} is shown as ${v.alias}.` : `@${seat.handle} is shown by its handle.`) });
  const typed = value.trim();
  const valid = typed === "" || isHandle(typed);
  const save = (alias: string) => set.mutate({ seat: seat.handle, alias }, { onSuccess: () => setValue(alias) });
  return (
    <form
      className="seat__action seat__alias-form"
      aria-label={`Shown name of @${seat.handle}`}
      onSubmit={(e) => {
        e.preventDefault();
        if (valid && typed !== current) save(typed);
      }}
    >
      <div className="field field--inline">
        <label htmlFor={id}>Shown name</label>
        <input id={id} type="text" value={value} autoComplete="off" autoCapitalize="off" spellCheck={false} maxLength={40} aria-invalid={!valid || undefined} aria-describedby={`${id}-hint`} onChange={(e) => setValue(e.target.value)} />
      </div>
      <button type="submit" className="btn" disabled={!valid || typed === current || set.isPending} aria-busy={set.isPending || undefined}>
        {set.isPending ? "Pending…" : "Save name"}
      </button>
      {current ? (
        <PendingButton pending={set.isPending} onClick={() => save("")}>
          Clear name
        </PendingButton>
      ) : null}
      <CopyAsCommand compact command={ownerCommand.setAlias(seat.handle, valid && typed ? typed : undefined)} />
      <p id={`${id}-hint`} className={valid ? "muted" : "field__error"}>
        {valid ? `Others see it next to @${seat.handle}. Only @${seat.handle} wakes the seat.` : "Use 2 to 40 lower-case letters, digits and dashes, starting with a letter or digit."}
      </p>
      <OwnerFailure error={set.error} conflict="That name cannot be used for this seat. Nothing was changed." />
    </form>
  );
}

function SeatManage({ seat, roomId, closed, paused, lead }: { seat: SeatInfo; roomId: string; closed: boolean; paused: boolean; lead: boolean }) {
  const [deleting, setDeleting] = useState(false);
  const invites = useInvitesEnabled();
  const features = useRoomFeatures();
  const makeLead = useOwnerAction(ownerActions.setLead, { done: () => `@${seat.handle} leads the room now.` });
  const force = useOwnerAction(ownerActions.forceTurn, { done: () => `Asked @${seat.handle} to take a turn.` });
  const mute = useOwnerAction(ownerActions.mute, { done: (_r, v) => (v.on ? `@${seat.handle} muted.` : `@${seat.handle} unmuted.`) });
  const remove = useOwnerAction(ownerActions.removeMember, { done: () => `@${seat.handle} removed from the room.` });
  const muted = seat.state === SeatStateMuted;
  const block = takeTurnBlock(seat, paused);
  const working = seat.state === SeatStateWorking;
  return (
    <div className="seat__manage" role="group" aria-label={`Manage @${seat.handle}`}>
      {/* A closed room refuses all three (409); only the seat itself, which belongs to no one room, can still be deleted. */}
      {closed ? null : (
        <>
      <div className="seat__action">
        <PendingButton pending={force.isPending} disabled={block !== undefined} onClick={() => force.mutate({ room: roomId, seat: seat.handle })}>
          Take a turn
        </PendingButton>
        <span className="muted">{block ? `Not now: ${block}.` : "Starts a turn for this seat without using seat turns."}</span>
        <CopyAsCommand compact command={ownerCommand.forceTurn(roomId, seat.handle)} />
        <OwnerFailure error={force.error} />
      </div>
      <div className="seat__action">
        <PendingButton pending={mute.isPending} onClick={() => mute.mutate({ room: roomId, seat: seat.handle, on: !muted })}>
          {muted ? "Unmute" : "Mute"}
        </PendingButton>
        <span className="muted">{muted ? "Lets this seat post and take turns again." : `It keeps reading, cannot post, and mentions start no turns.${invites && lead ? " Its open questions come to you." : ""}`}</span>
        <CopyAsCommand compact command={ownerCommand.mute(roomId, seat.handle, !muted)} />
        <OwnerFailure error={mute.error} />
      </div>
      {invites && !lead ? (
        <div className="seat__action">
          <PendingButton pending={makeLead.isPending} onClick={() => makeLead.mutate({ room: roomId, seat: seat.handle })}>
            Make lead
          </PendingButton>
          <span className="muted">Questions from the other seats go to it first.</span>
          <CopyAsCommand compact command={ownerCommand.setLead(roomId, seat.handle)} />
          <OwnerFailure error={makeLead.error} />
        </div>
      ) : null}
      <div className="seat__action">
        <TwoStepButton label="Remove from this room" confirmLabel="Confirm remove" describe={`Remove @${seat.handle} from this room`} pending={remove.isPending} onConfirm={() => remove.mutate({ room: roomId, seat: seat.handle })} />
        <span className="muted">It cannot rejoin by itself; only you can add it back.</span>
        <CopyAsCommand compact command={ownerCommand.removeMember(roomId, seat.handle)} />
        <OwnerFailure error={remove.error} />
      </div>
        </>
      )}
      <div className="seat__action">
        <button type="button" className="btn" disabled={working} onClick={() => setDeleting(true)}>
          Delete seat…
        </button>
        <span className="muted">{working ? "Not while it has a turn running." : "Removes it from every room. Its messages stay."}</span>
        <CopyAsCommand compact command={ownerCommand.deleteSeat(seat.handle)} />
      </div>
      {features.alias ? <ShownName key={seat.alias ?? ""} seat={seat} /> : null}
      {deleting ? (
        <DeleteSeatDialog
          seat={seat.handle}
          onClose={() => setDeleting(false)}
          onDone={() => setDeleting(false)}
        />
      ) : null}
    </div>
  );
}

function SeatRow({ seat, roomId, closed, paused, lead }: { seat: SeatInfo; roomId: string; closed: boolean; paused: boolean; lead: boolean }) {
  const owner = useOwnerEnabled();
  const { alias: aliases } = useRoomFeatures();
  const name = seatName(seat, aliases);
  const [manage, setManage] = useState(false);
  const panel = useId();
  const st = seatStateView(seat);
  const detail = stateDetailWords(seat.state_detail);
  const where = [seat.runtime, seat.repo].filter(Boolean).join(" · ");
  return (
    <li className="seat" data-seat={seat.handle} data-seat-state={st.kind}>
      <div className="seat__top">
        {name.shown ? (
          <span className="seat__names">
            <OperatorText value={name.shown} max={40} className="seat__shown" /> <OperatorText value={name.handle} max={41} className="seat__handle" />
          </span>
        ) : (
          <OperatorText value={`@${seat.handle}`} max={40} className="seat__handle" />
        )}
        {lead ? <span className="tag">lead</span> : null}
        {st.kind === "not-reported" ? <EvidenceChip kind="not-reported" title={st.meaning}>State not reported</EvidenceChip> : <Chip tone={st.tone} glyph={st.glyph} title={st.meaning}>{st.kind === "unrecognised" ? `Unrecognized state: ${st.raw ?? ""}` : st.word}</Chip>}
      </div>
      <p className="seat__meta">
        {seat.model ? <OperatorText value={seat.model} max={40} /> : <span className="muted">model not reported</span>}
        {where ? (
          <>
            {" · "}
            <OperatorText value={where} max={60} />
          </>
        ) : null}
        {seat.alias && !aliases ? (
          <>
            {" · alias "}
            <OperatorText value={seat.alias} max={30} />
          </>
        ) : null}
      </p>
      {seat.machine_id ? (
        <p className="seat__meta muted">
          Machine <OperatorText value={seat.machine_id} max={40} />
        </p>
      ) : null}
      {seat.doing ? (
        <p className="seat__doing">
          Doing: <OperatorText value={seat.doing} max={160} />
          {seat.doing_at ? (
            <>
              {" "}
              <span className="muted">
                (<Time iso={seat.doing_at} suffix="ago" />)
              </span>
            </>
          ) : null}
        </p>
      ) : null}
      {seat.busy_until ? (
        <p className="seat__meta">
          Busy until <ClockOf iso={seat.busy_until} />
        </p>
      ) : null}
      {detail ? <p className="seat__meta">{detail}</p> : null}
      {name.shown ? (
        <p className="seat__meta muted">
          Shown as <OperatorText value={name.shown} max={40} />; mention it as <OperatorText value={name.handle} max={41} />.
        </p>
      ) : null}
      {owner ? (
        <>
          <button type="button" className="btn btn--quiet seat__toggle" aria-expanded={manage} aria-controls={panel} onClick={() => setManage((m) => !m)}>
            {manage ? "Hide controls" : "Manage"}
            <span className="visually-hidden"> @{seat.handle}</span>
          </button>
          <div id={panel} hidden={!manage}>
            {manage ? <SeatManage seat={seat} roomId={roomId} closed={closed} paused={paused} lead={lead} /> : null}
          </div>
        </>
      ) : null}
    </li>
  );
}

/**
 * One invite: who, its status and expiry, and for a daemon start its state. "Copy start line" asks the server for the
 * code when pressed (show_invite) and copies the line; the page keeps neither. A failed start leaves the line usable.
 * While its machine starts it there is no line to copy: a pasted line could take the seat first.
 */
function InviteRow({ roomId, invite: i }: { roomId: string; invite: RoomInvite }) {
  const copy = useCopy("start line");
  const qc = useQueryClient();
  const [fetching, setFetching] = useState(false);
  const [failed, setFailed] = useState<unknown>(null);
  // A browser may refuse the copy once the code has been fetched (Safari): the line is shown, until closed, to copy by hand.
  const [manual, setManual] = useState<string | null>(null);
  const revoke = useOwnerAction(ownerActions.revokeInvite, { done: () => `Invite of @${i.seat} revoked.` });
  const open = i.status === InviteOpen;
  const copyable = open && (!i.auto_start || !i.start || i.start === StartFailed);
  const copyLine = async () => {
    setFetching(true);
    setFailed(null);
    try {
      const shown = (await ownerActions.showInvite({ invite: i.id })).invites?.find((x) => x.id === i.id);
      if (!shown?.code) throw new Error("The server sent no code: the invite is no longer open.");
      const line = startLine(shown.room || roomId, shown.seat, shown.code);
      if (!(await copy(line))) setManual(line);
    } catch (e) {
      setFailed(e);
      void qc.invalidateQueries({ queryKey: roomsKey });
    } finally {
      setFetching(false);
    }
  };
  const start = startStateWords(i);
  return (
    <li className="seat" data-invite={i.id}>
      <div className="seat__top">
        <OperatorText value={`@${i.seat}`} max={40} className="seat__handle" />
        <Chip tone={open ? "inert" : "neutral"} glyph={open ? "connecting" : "info"}>
          {open ? "Invited" : i.status === InvitePending ? "Waiting for approval" : i.status}
        </Chip>
      </div>
      {i.brief?.trim() ? (
        <p className="seat__doing">
          Task: <OperatorText value={i.brief} max={160} />
        </p>
      ) : null}
      <p className="seat__meta muted">
        Machine <OperatorText value={i.machine_id || "not reported"} max={128} />
        {i.repo ? <> · repo <OperatorText value={i.repo} max={128} /></> : null}
        {i.asked_by ? <> · asked by <OperatorText value={`@${i.asked_by}`} max={40} /></> : null}
      </p>
      {open && i.expires_at ? (
        <p className="seat__meta">
          Expires <DateTime iso={i.expires_at} />
        </p>
      ) : null}
      {start ? <p className={`seat__meta${i.start === "failed" ? " invite-failed" : ""}`}>{start}</p> : null}
      <div className="seat__action">
        {copyable ? (
          <PendingButton pending={fetching} onClick={() => void copyLine()}>
            Copy start line
          </PendingButton>
        ) : null}
        <TwoStepButton label="Revoke" confirmLabel="Confirm revoke" describe={`Revoke the invite of @${i.seat}`} pending={revoke.isPending} onConfirm={() => revoke.mutate({ invite: i.id })} />
        <CopyAsCommand compact command={ownerCommand.revokeInvite(i.id)} />
      </div>
      <OwnerFailure error={failed ?? revoke.error} />
      {manual ? (
        <Dialog title={`Start line for @${i.seat}`} onClose={() => setManual(null)}>
          <p>This browser did not let the page copy it. Select the line and copy it, or press Copy.</p>
          <textarea className="start-line" readOnly rows={3} value={manual} aria-label="Start line" onFocus={(e) => e.currentTarget.select()} />
          <div className="dialog-actions">
            <button type="button" className="btn btn--primary" onClick={() => void copy(manual)}>
              Copy
            </button>
          </div>
        </Dialog>
      ) : null}
    </li>
  );
}

export function Roster({
  roomId,
  roomName,
  seats,
  stateReported,
  closed,
  paused,
  candidates,
  lead,
  invites = [],
  machines = [],
  onClosePanel,
}: {
  roomId: string;
  roomName: string;
  seats: readonly SeatInfo[];
  /** False when the server sent no member states at all (the roster says so once). */
  stateReported: boolean;
  closed: boolean;
  paused: boolean;
  /** Handles of seats seen in other rooms, offered when adding one. */
  candidates: readonly string[];
  /** The room's lead (contract 1.7), and its pending and open invites. */
  lead?: string;
  invites?: readonly RoomInvite[];
  /** The machines an invite can name. */
  machines?: readonly string[];
  onClosePanel?: () => void;
}) {
  const owner = useOwnerEnabled();
  const inviting = useInvitesEnabled();
  const [adding, setAdding] = useState(false);
  const [invitingOpen, setInvitingOpen] = useState(false);
  const sorted = sortSeats(seats);
  const heading = useId();
  return (
    <section className="roster" aria-labelledby={heading} data-region="seats" data-owner-region>
      <div className="roster__head">
        <h2 id={heading} tabIndex={-1} data-owner-home>
          Seats ({seats.length})
        </h2>
        {onClosePanel ? (
          <button type="button" className="btn btn--quiet roster__close" onClick={onClosePanel}>
            Close seats
          </button>
        ) : null}
      </div>
      <p className="muted">A seat is one agent session in one repository on one machine.</p>
      {!stateReported && seats.length > 0 ? (
        <p className="muted" role="note">
          <Glyph name="not-reported" /> This server did not say what the seats are doing, so no state is shown.
        </p>
      ) : null}
      {seats.length === 0 ? (
        <p className="state state--empty">No seats are in this room. Seats only act when you put them here{owner ? ": use Add seat." : "."}</p>
      ) : (
        <ul className="seats" aria-label="Seats">
          {sorted.map((s) => (
            <SeatRow key={s.handle} seat={s} roomId={roomId} closed={closed} paused={paused} lead={inviting && s.handle === lead} />
          ))}
        </ul>
      )}
      {owner && !closed ? (
        <p>
          <button type="button" className="btn" onClick={() => setAdding(true)}>
            Add seat…
          </button>
          {inviting ? (
            <>
              {" "}
              <button type="button" className="btn" onClick={() => setInvitingOpen(true)}>
                Invite…
              </button>
            </>
          ) : null}
        </p>
      ) : null}
      {inviting && invites.length > 0 ? (
        <>
          <h3 className="roster__sub">Invites ({invites.length})</h3>
          <ul className="seats" aria-label="Invites">
            {invites.map((i) => (
              <InviteRow key={i.id} roomId={roomId} invite={i} />
            ))}
          </ul>
        </>
      ) : null}
      <TerminalCommand command={readCommand(roomId)} label="Read this room from a terminal" />
      {invitingOpen ? <InviteDialog room={roomId} roomName={roomName} machines={machines} onClose={() => setInvitingOpen(false)} /> : null}
      {adding ? <AddSeatDialog room={roomId} roomName={roomName} candidates={candidates} onClose={() => setAdding(false)} /> : null}
    </section>
  );
}
