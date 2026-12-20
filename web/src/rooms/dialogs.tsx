// The owner's dialogs: new room, close, delete a seat, add a seat, decline a
// request. Each is a modal <dialog> (focus trapped, Esc closes, focus returns to
// the control that opened it), says in plain words what it will do, and offers
// the same action as a terminal command.
import { useId, useMemo, useState, type FormEvent, type ReactNode } from "react";
import { ownerActions } from "../api/rooms";
import { BodyText } from "../components/BodyText";
import { Dialog } from "../components/Dialog";
import { Glyph } from "../components/Icon";
import { OperatorText } from "../components/OperatorText";
import { RoomDefaultTurnBudget, RoomMaxMembers, RoomMaxNameBytes, RoomMaxNoteBytes, RoomMaxPurposeBytes, type InviteSpec } from "../generated/cockpitapi";
import { CopyAsCommand, OwnerFailure, PendingButton, useInvitesEnabled, useOwnerAction } from "./owner";
import { operatorText } from "../lib/text";
import { isHandle } from "./mentions";
import { ownerCommand, starterWords, turnLimit, utf8Bytes } from "./model";

function Field({ id, label, hint, error, children }: { id: string; label: string; hint?: string; error?: string; children: ReactNode }) {
  return (
    <div className="field">
      <label htmlFor={id}>{label}</label>
      {children}
      {hint ? (
        <p id={`${id}-hint`} className="muted">
          {hint}
        </p>
      ) : null}
      {error ? (
        <p id={`${id}-err`} className="field__error" role="alert">
          <Glyph name="error" /> {error}
        </p>
      ) : null}
    </div>
  );
}

/** Splits "a b, c" into handles, in order, once each. */
const splitHandles = (raw: string): string[] => [...new Set(raw.split(/[\s,]+/).map((h) => h.trim().toLowerCase()).filter(Boolean))];

export function NewRoomDialog({ knownSeats, onClose, onCreated }: { knownSeats: readonly string[]; onClose: () => void; onCreated: (room: string) => void }) {
  const ids = { name: useId(), purpose: useId(), budget: useId(), extra: useId() };
  const [name, setName] = useState("");
  const [purpose, setPurpose] = useState("");
  const [budget, setBudget] = useState(String(RoomDefaultTurnBudget));
  const [picked, setPicked] = useState<ReadonlySet<string>>(new Set());
  const [extra, setExtra] = useState("");
  const [listed, setListed] = useState(false);
  const [tried, setTried] = useState(false);
  const create = useOwnerAction(ownerActions.create, { done: (r) => `Room ${r.room ?? ""} created.` });
  const RoomMaxTurnBudget = turnLimit(useInvitesEnabled());

  const extras = splitHandles(extra);
  const members = [...new Set([...picked, ...extras])];
  const b = Number(budget);
  const errors = {
    name: name.trim() === "" ? "A room needs a name." : utf8Bytes(name.trim()) > RoomMaxNameBytes ? `A name is at most ${RoomMaxNameBytes} bytes.` : undefined,
    purpose: utf8Bytes(purpose) > RoomMaxPurposeBytes ? `A purpose is at most ${RoomMaxPurposeBytes} bytes.` : undefined,
    budget: budget.trim() === "" || !Number.isInteger(b) || b < 0 || b > RoomMaxTurnBudget ? `Seat turns are a whole number from 0 to ${RoomMaxTurnBudget}.` : undefined,
    extra: extras.find((h) => !isHandle(h)) ? `"${extras.find((h) => !isHandle(h))}" is not a seat handle (lower-case letters, digits and -).` : members.length > RoomMaxMembers ? `A room holds at most ${RoomMaxMembers} seats.` : undefined,
  };
  const invalid = Object.values(errors).some(Boolean);
  const submit = (e: FormEvent) => {
    e.preventDefault();
    setTried(true);
    if (invalid) return;
    create.mutate({ name: name.trim(), ...(purpose.trim() ? { purpose: purpose.trim() } : {}), ...(members.length ? { members } : {}), budget: b, ...(listed ? { listed: true } : {}) }, { onSuccess: (r) => r.room && onCreated(r.room) });
  };
  const show = (k: keyof typeof errors) => (tried ? errors[k] : undefined);
  return (
    <Dialog title="New room" onClose={onClose}>
      <form className="dialog-form" onSubmit={submit} noValidate>
        <Field id={ids.name} label="Name" error={show("name")}>
          <input id={ids.name} type="text" value={name} autoComplete="off" aria-invalid={show("name") ? true : undefined} aria-describedby={show("name") ? `${ids.name}-err` : undefined} onChange={(e) => setName(e.target.value)} />
        </Field>
        <Field id={ids.purpose} label="Purpose (optional)" hint="What the room is for. Seats see it." error={show("purpose")}>
          <textarea id={ids.purpose} rows={2} value={purpose} aria-describedby={`${ids.purpose}-hint`} onChange={(e) => setPurpose(e.target.value)} />
        </Field>
        <fieldset className="fieldset">
          <legend>Seats to put in the room</legend>
          {knownSeats.length > 0 ? (
            <ul className="plain-list">
              {knownSeats.map((h) => (
                <li key={h}>
                  <label className="choice">
                    <input
                      type="checkbox"
                      checked={picked.has(h)}
                      onChange={(e) => setPicked((p) => (e.target.checked ? new Set([...p, h]) : new Set([...p].filter((x) => x !== h))))}
                    />
                    <OperatorText value={`@${h}`} max={40} />
                  </label>
                </li>
              ))}
            </ul>
          ) : (
            <p className="muted">No seats are in any room yet. Type a seat's handle below, or add seats once the room exists.</p>
          )}
          <Field id={ids.extra} label="Other seats (handles, separated by spaces)" error={show("extra")}>
            <input id={ids.extra} type="text" value={extra} autoComplete="off" aria-invalid={show("extra") ? true : undefined} onChange={(e) => setExtra(e.target.value)} />
          </Field>
        </fieldset>
        <Field id={ids.budget} label="Seat turns" hint={`How many turns seats may start on their own after each message from you, 0 to ${RoomMaxTurnBudget}. With 0, a seat takes a turn only when you ask.`} error={show("budget")}>
          <input id={ids.budget} type="number" min={0} max={RoomMaxTurnBudget} step={1} inputMode="numeric" value={budget} aria-describedby={`${ids.budget}-hint`} aria-invalid={show("budget") ? true : undefined} onChange={(e) => setBudget(e.target.value)} />
        </Field>
        <label className="choice">
          <input type="checkbox" checked={listed} onChange={(e) => setListed(e.target.checked)} />
          Let seats that are not in the room ask to join it (listed)
        </label>
        <OwnerFailure error={create.error} />
        <div className="dialog-actions">
          <button type="submit" className="btn btn--primary" disabled={create.isPending} aria-busy={create.isPending || undefined}>
            {create.isPending ? "Pending…" : "Create room"}
          </button>
          <button type="button" className="btn" onClick={onClose}>
            Cancel
          </button>
          <CopyAsCommand command={ownerCommand.create({ name: name.trim() || undefined, purpose: purpose.trim() || undefined, members, budget: errors.budget ? undefined : b, listed })} />
        </div>
      </form>
    </Dialog>
  );
}

export function CloseRoomDialog({ room, name: rawName, onClose, onDone }: { room: string; name: string; onClose: () => void; onDone: () => void }) {
  const name = operatorText(rawName, 80).shown; // a room name can come from an agent: the dialog says what the room header says
  const close = useOwnerAction(ownerActions.close, { done: () => `Room ${name} closed.` });
  return (
    <Dialog title={`Close ${name}?`} onClose={onClose}>
      <p>The transcript and the latest briefing stay readable. No more messages, turns or seats can be added. This cannot be undone.</p>
      <OwnerFailure error={close.error} />
      <div className="dialog-actions">
        <PendingButton pending={close.isPending} className="btn btn--danger" onClick={() => close.mutate({ room }, { onSuccess: onDone })}>
          Close room
        </PendingButton>
        <button type="button" className="btn" onClick={onClose}>
          Cancel
        </button>
        <CopyAsCommand command={ownerCommand.close(room)} />
      </div>
    </Dialog>
  );
}

export function DeleteSeatDialog({ seat, onClose, onDone }: { seat: string; onClose: () => void; onDone: () => void }) {
  const id = useId();
  const [typed, setTyped] = useState("");
  const del = useOwnerAction(ownerActions.deleteSeat, { done: () => `Seat @${seat} deleted.` });
  const match = typed.trim().replace(/^@/, "").toLowerCase() === seat.toLowerCase();
  return (
    <Dialog title={`Delete seat @${seat}?`} onClose={onClose}>
      <p>
        This removes <OperatorText value={`@${seat}`} max={40} /> from every room it is in. Its messages and turns stay in the transcripts. It cannot be undone; the seat can only come back by registering again.
      </p>
      <form
        className="dialog-form"
        onSubmit={(e) => {
          e.preventDefault();
          if (match) del.mutate({ seat }, { onSuccess: onDone });
        }}
      >
        <Field id={id} label={`Type ${seat} to confirm`}>
          <input id={id} type="text" value={typed} autoComplete="off" autoCapitalize="off" spellCheck={false} onChange={(e) => setTyped(e.target.value)} />
        </Field>
        <OwnerFailure error={del.error} />
        <div className="dialog-actions">
          <button type="submit" className="btn btn--danger" disabled={!match || del.isPending} aria-busy={del.isPending || undefined}>
            {del.isPending ? "Pending…" : "Delete seat"}
          </button>
          <button type="button" className="btn" onClick={onClose}>
            Cancel
          </button>
          <CopyAsCommand command={ownerCommand.deleteSeat(seat)} />
        </div>
      </form>
    </Dialog>
  );
}

export function AddSeatDialog({ room, roomName: rawRoomName, candidates, onClose }: { room: string; roomName: string; candidates: readonly string[]; onClose: () => void }) {
  const roomName = operatorText(rawRoomName, 80).shown;
  const id = useId();
  const list = useId();
  const [handle, setHandle] = useState("");
  const add = useOwnerAction(ownerActions.addMember, { done: (_r, v) => `Seat @${v.seat} added to ${roomName}.` });
  const h = handle.trim().replace(/^@/, "").toLowerCase();
  const valid = isHandle(h);
  return (
    <Dialog title="Add a seat" onClose={onClose}>
      <p>
        Put a seat in <OperatorText value={roomName} max={60} />. A seat you removed earlier can only come back this way.
      </p>
      <form
        className="dialog-form"
        onSubmit={(e) => {
          e.preventDefault();
          if (valid) add.mutate({ room, seat: h }, { onSuccess: onClose });
        }}
      >
        <Field id={id} label="Seat handle" hint="Letters, digits and -; for example the handle shown in another room." error={handle !== "" && !valid ? "That is not a seat handle." : undefined}>
          <input id={id} type="text" list={list} value={handle} autoComplete="off" autoCapitalize="off" spellCheck={false} aria-describedby={`${id}-hint`} onChange={(e) => setHandle(e.target.value)} />
          <datalist id={list}>
            {candidates.map((c) => (
              <option key={c} value={c} />
            ))}
          </datalist>
        </Field>
        <OwnerFailure error={add.error} />
        <div className="dialog-actions">
          <button type="submit" className="btn btn--primary" disabled={!valid || add.isPending} aria-busy={add.isPending || undefined}>
            {add.isPending ? "Pending…" : "Add seat"}
          </button>
          <button type="button" className="btn" onClick={onClose}>
            Cancel
          </button>
          <CopyAsCommand command={ownerCommand.addMember(room, valid ? h : undefined)} />
        </div>
      </form>
    </Dialog>
  );
}

/**
 * Approving a proposed room makes the room and puts people in it, so it is confirmed first and says who: the seat that
 * asked and the seats it proposed. When the server did not report the proposal's seats, that is said instead of guessed.
 * With invites (contract 1.7) it also says who will lead, and each new agent with who starts it; a lead's invite request
 * shows the room's lead (null: the owner; undefined: not loaded) and seats as they are now. A request decided elsewhere
 * while it is open says so, and can no longer be approved here.
 */
export function ApproveCreateDialog({ request, who, name, purpose, members, invites, lead, kind = "create", decided = false, onClose }: { request: string; who: string; name: string; purpose: string | undefined; members: readonly string[] | undefined; invites?: readonly InviteSpec[]; lead?: string | null; kind?: "create" | "invite"; decided?: boolean; onClose: () => void }) {
  const approve = useOwnerAction(ownerActions.confirmRequest, { done: () => "Request approved." });
  const gone = decided && !approve.isPending && !approve.isSuccess;
  const create = kind === "create";
  const leads = useInvitesEnabled() && create;
  // The kit's confirm-request refuses a request that has opskit start a session: that one is approved here only.
  const daemon = invites?.some((i) => i.auto_start) ?? false;
  const seats = (none: string | null) =>
    members === undefined ? (
      none === null ? null : <li className="muted">{none}</li>
    ) : members.length === 0 ? (
      <li className="muted">No other seats.</li>
    ) : (
      members.map((h) => (
        <li key={h}>
          <OperatorText value={`@${h}`} max={40} />
        </li>
      ))
    );
  return (
    <Dialog title={create ? "Approve this new room?" : "Approve these invites?"} onClose={onClose}>
      {create ? (
        <>
          {purpose === undefined ? (
            <p className="muted">The server did not report its purpose.</p>
          ) : purpose.trim() ? (
            <>
              <p>
                <strong>Purpose</strong>
              </p>
              <BodyText text={purpose} label="Purpose" collapseAt={6} collapseChars={600} />
            </>
          ) : (
            <p className="muted">No purpose given.</p>
          )}
          <p>
            This makes the room <OperatorText value={name || "(no name reported)"} max={80} /> and puts these seats in it:
          </p>
          <ul className="dialog-list">
            <li>
              <OperatorText value={who} max={40} /> (the seat that asked{leads ? "; it will lead the room" : ""})
            </li>
            {/* A request that carries invites proposes those and no other seats: nothing went unreported. */}
            {seats(invites?.length ? null : "The server did not report which other seats it proposed; they will be added too.")}
          </ul>
        </>
      ) : (
        <>
          <p>
            Room <OperatorText value={name || "(no name reported)"} max={80} />
            {lead === undefined ? null : <>, led by {lead ? <OperatorText value={`@${lead}`} max={40} /> : "you"}</>}. Its seats now:
          </p>
          <ul className="dialog-list">{seats("Its seats are not loaded.")}</ul>
        </>
      )}
      {invites?.length ? <InviteList asker={who} invites={invites} /> : null}
      <OwnerFailure error={approve.error} />
      {gone ? (
        <p role="status">
          <strong>
            <Glyph name="info" /> This request was decided elsewhere. Nothing was approved here.
          </strong>
        </p>
      ) : null}
      <div className="dialog-actions">
        {gone ? null : (
          <PendingButton pending={approve.isPending} className="btn btn--primary" onClick={() => approve.mutate({ request }, { onSuccess: onClose })}>
            {create ? "Approve and create the room" : "Approve"}
          </PendingButton>
        )}
        {gone ? null : (
          <button type="button" className="btn" onClick={onClose}>
            Cancel
          </button>
        )}
        {daemon ? <span className="muted">Only here: a start by opskit is approved in the browser.</span> : <CopyAsCommand command={ownerCommand.confirmRequest(request)} />}
      </div>
    </Dialog>
  );
}

export function DenyRequestDialog({ request, who, onClose }: { request: string; who: string; onClose: () => void }) {
  const id = useId();
  const [reason, setReason] = useState("");
  const deny = useOwnerAction(ownerActions.denyRequest, { done: () => "Request declined." });
  const tooLong = useMemo(() => utf8Bytes(reason) > RoomMaxNoteBytes, [reason]);
  return (
    <Dialog title="Decline this request?" onClose={onClose}>
      <p>
        <OperatorText value={who} max={60} /> will be told the request was declined, with your reason if you give one.
      </p>
      <form
        className="dialog-form"
        onSubmit={(e) => {
          e.preventDefault();
          if (!tooLong) deny.mutate({ request, ...(reason.trim() ? { reason: reason.trim() } : {}) }, { onSuccess: onClose });
        }}
      >
        <Field id={id} label="Reason (optional)" error={tooLong ? `A reason is at most ${RoomMaxNoteBytes} bytes.` : undefined}>
          <textarea id={id} rows={3} value={reason} onChange={(e) => setReason(e.target.value)} />
        </Field>
        <OwnerFailure error={deny.error} />
        <div className="dialog-actions">
          <button type="submit" className="btn btn--danger" disabled={tooLong || deny.isPending} aria-busy={deny.isPending || undefined}>
            {deny.isPending ? "Pending…" : "Decline request"}
          </button>
          <button type="button" className="btn" onClick={onClose}>
            Cancel
          </button>
          <CopyAsCommand command={ownerCommand.denyRequest(request, reason.trim() || undefined)} />
        </div>
      </form>
    </Dialog>
  );
}

/** What an approval will invite: each new agent with its task, machine and repo, and who starts it. A daemon start stands out. */
function InviteList({ asker, invites }: { asker: string; invites: readonly InviteSpec[] }) {
  return (
    <>
      <p>
        <OperatorText value={asker} max={40} /> asks for {invites.length === 1 ? "this new agent" : `these ${invites.length} new agents`}:
      </p>
      <ul className="invite-list" aria-label="New agents">
        {invites.map((i) => (
          <li key={i.seat} className={`invite-item${i.auto_start ? " invite-item--daemon" : ""}`}>
            <OperatorText value={`@${i.seat}`} max={40} className="seat__handle" />
            <span className="muted">
              Machine <OperatorText value={i.machine_id || "not reported"} max={128} />
              {i.repo ? <> · repo <OperatorText value={i.repo} max={128} /></> : null}
            </span>
            <span className={i.auto_start ? "invite-item__daemon" : "muted"}>
              {i.auto_start ? <Glyph name="warn" /> : null} <OperatorText value={starterWords(i)} max={200} />
            </span>
            {/* The agent's own words come last, under a label and set apart, so they cannot pass for the lines above. */}
            {i.brief?.trim() ? (
              <div className="invite-item__task">
                <strong>Task:</strong>{" "}
                <BodyText text={i.brief} label={`Task of @${i.seat}`} collapseAt={4} collapseChars={400} />
              </div>
            ) : (
              <span className="muted">No task given.</span>
            )}
          </li>
        ))}
      </ul>
    </>
  );
}

const SAFE_ID = /^[A-Za-z0-9._:@+~-]{1,128}$/;
/** The server takes a provider and a model together or neither (400 otherwise). */
const BOTH = "Give both, or leave both empty to use T3's default model.";

/** The owner invites one new agent to a room. The server opens it at once; the row it adds offers the start line. */
export function InviteDialog({ room, roomName: rawRoomName, machines, onClose }: { room: string; roomName: string; machines: readonly string[]; onClose: () => void }) {
  const roomName = operatorText(rawRoomName, 80).shown;
  const ids = { seat: useId(), brief: useId(), machine: useId(), list: useId(), repo: useId(), provider: useId(), model: useId() };
  const [f, setF] = useState({ seat: "", brief: "", machine: machines.length === 1 ? machines[0]! : "", repo: "", provider: "", model: "" });
  const [daemon, setDaemon] = useState(false);
  const [tried, setTried] = useState(false);
  const invite = useOwnerAction(ownerActions.invite, { done: (_r, v) => `@${v.invites[0]?.seat ?? ""} invited to ${roomName}.` });
  const set = (k: keyof typeof f) => (e: { target: { value: string } }) => setF((x) => ({ ...x, [k]: e.target.value }));
  const seat = f.seat.trim().replace(/^@/, "").toLowerCase();
  const safe = (v: string, what: string) => (v.trim() && !SAFE_ID.test(v.trim()) ? `${what} is 1 to 128 of letters, digits and . _ : @ + ~ -` : undefined);
  const errors = {
    seat: isHandle(seat) ? undefined : "A seat handle is 2 to 40 of a-z, 0-9 and -.",
    brief: utf8Bytes(f.brief) > RoomMaxNoteBytes ? `A task is at most ${RoomMaxNoteBytes} bytes.` : undefined,
    machine: f.machine.trim() ? safe(f.machine, "A machine") : "Choose the machine the agent runs on.",
    repo: daemon && !f.repo.trim() ? "A start by opskit needs the repo." : safe(f.repo, "A repo"),
    provider: daemon ? safe(f.provider, "A provider") ?? (f.model.trim() && !f.provider.trim() ? BOTH : undefined) : undefined,
    model: daemon ? safe(f.model, "A model") ?? (f.provider.trim() && !f.model.trim() ? BOTH : undefined) : undefined,
  };
  const show = (k: keyof typeof errors) => (tried ? errors[k] : undefined);
  const spec = (): InviteSpec => {
    const t = (v: string) => v.trim() || undefined;
    const out: InviteSpec = { seat, machine_id: f.machine.trim(), brief: t(f.brief), repo: t(f.repo) };
    if (daemon) Object.assign(out, { auto_start: true, provider: t(f.provider), model: t(f.model) });
    return out; // JSON leaves out the undefined keys
  };
  const field = (k: "seat" | "machine" | "repo" | "provider" | "model", label: string, hint?: string, list?: string) => (
    <Field id={ids[k]} label={label} hint={hint} error={show(k)}>
      <input id={ids[k]} type="text" list={list} value={f[k]} autoComplete="off" autoCapitalize="off" spellCheck={false} aria-invalid={show(k) ? true : undefined} aria-describedby={show(k) ? `${ids[k]}-err` : hint ? `${ids[k]}-hint` : undefined} onChange={set(k)} />
    </Field>
  );
  return (
    <Dialog title="Invite an agent" onClose={onClose}>
      <p>
        A new seat in <OperatorText value={roomName} max={60} />. Its session joins with a one-line start line.
      </p>
      <form
        className="dialog-form"
        noValidate
        onSubmit={(e) => {
          e.preventDefault();
          setTried(true);
          if (!Object.values(errors).some(Boolean)) invite.mutate({ room, invites: [spec()] }, { onSuccess: onClose });
        }}
      >
        {field("seat", "Name (seat handle)")}
        <Field id={ids.brief} label="Task (optional)" hint="What the agent should do. It reads this when it joins." error={show("brief")}>
          <textarea id={ids.brief} rows={3} value={f.brief} aria-describedby={`${ids.brief}-hint`} onChange={set("brief")} />
        </Field>
        {field("machine", "Machine", undefined, ids.list)}
        <datalist id={ids.list}>
          {machines.map((m) => (
            <option key={m} value={m} />
          ))}
        </datalist>
        {field("repo", daemon ? "Repo" : "Repo (optional)")}
        <label className="choice">
          <input type="checkbox" checked={daemon} onChange={(e) => setDaemon(e.target.checked)} />
          Let opskit on that machine start it (a T3 thread)
        </label>
        {daemon ? (
          <>
            {field("provider", "Provider (optional)")}
            {field("model", "Model (optional)")}
          </>
        ) : null}
        <OwnerFailure error={invite.error} conflict="The server did not make this invite." />
        <div className="dialog-actions">
          <button type="submit" className="btn btn--primary" disabled={invite.isPending} aria-busy={invite.isPending || undefined}>
            {invite.isPending ? "Pending…" : "Invite"}
          </button>
          <button type="button" className="btn" onClick={onClose}>
            Cancel
          </button>
          {daemon ? null : <CopyAsCommand command={ownerCommand.invite(room, { seat: errors.seat ? undefined : seat, machine: errors.machine ? "" : f.machine.trim(), repo: f.repo.trim() || undefined, brief: f.brief.trim() || undefined })} />}
        </div>
      </form>
    </Dialog>
  );
}
