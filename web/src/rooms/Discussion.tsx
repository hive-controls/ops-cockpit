// A room's timed discussion (contract 1.8, rooms.discussion): one compact button, always in view next to Send, that says
// until when one is on and how many of its 60 turns are used, or why the last one ended; it opens a dialog with the
// rest and the controls. "Start a discussion…" sits in the room's actions row. The owner starts one, changes its end or
// ends it here. Every request here is sent from a click: nothing in this
// file sends from a timer or an effect, because the server cannot tell a click from a timer and a discussion counts only
// while a person is here (the safety test in RoomsDiscussion.test.tsx fails if anything does).
import { useEffect, useId, useRef, useState, type ReactNode } from "react";
import { createPortal } from "react-dom";
import { ownerActions } from "../api/rooms";
import { Dialog } from "../components/Dialog";
import { Glyph } from "../components/Icon";
import { useAnnounce } from "../components/LiveRegion";
import { serverNow, useNow } from "../lib/time";
import type { RoomDiscussion } from "../generated/cockpitapi";
import {
  DEFAULT_DISCUSSION_MINUTES,
  DISCUSSION_LIMIT_WORDS,
  DISCUSSION_MINUTES,
  discussionLabel,
  discussionNextEnd,
  discussionOnWords,
  discussionView,
  ownerCommand,
  type DiscussionView,
} from "./model";
import { CopyAsCommand, OwnerFailure, TwoStepButton, useOwnerAction, useOwnerEnabled } from "./owner";

/** What a 403 means for this action: the server did not take the request as the signed-in person in this browser. */
const NOT_A_PERSON = "The server did not take this as you, signed in to this page, so nothing changed.";

function MinutesField({ id, value, onChange }: { id: string; value: number; onChange: (n: number) => void }) {
  return (
    <div className="field">
      <label htmlFor={id}>How long, from now</label>
      <select id={id} value={value} onChange={(e) => onChange(Number(e.target.value))}>
        {DISCUSSION_MINUTES.map((m) => (
          <option key={m} value={m}>
            {m} minutes
          </option>
        ))}
      </select>
    </div>
  );
}

/** Start one, or change the end of the running one. The request is sent by the dialog's button, and only by it. */
function DiscussDialog({ room, change, turnsUsed, onClose }: { room: string; change: boolean; turnsUsed: number; onClose: () => void }) {
  const id = useId();
  const [minutes, setMinutes] = useState(DEFAULT_DISCUSSION_MINUTES);
  const discuss = useOwnerAction(ownerActions.discuss, { done: (_r, v) => (change ? `The discussion now ends ${v.minutes} minutes from now.` : `Discussion started for ${v.minutes} minutes.`) });
  return (
    <Dialog title={change ? "Change when the discussion ends?" : "Start a discussion?"} onClose={onClose}>
      {change ? (
        <p>It will end the chosen time from now. The {turnsUsed === 1 ? "1 turn" : `${turnsUsed} turns`} used so far still count.</p>
      ) : (
        <p>While it is on, every message here reaches every seat in the room, and a seat replies only when it adds something new. Its turns use no seat turns.</p>
      )}
      <form
        className="dialog-form"
        onSubmit={(e) => {
          e.preventDefault();
          // React passes a submit up its own tree, portals included: the composer's form, where this control sits, must
          // never take this dialog's submit for its own (it would send the draft).
          e.stopPropagation();
          discuss.mutate({ room, minutes }, { onSuccess: onClose });
        }}
      >
        <MinutesField id={`${id}-min`} value={minutes} onChange={setMinutes} />
        <p className="muted">{DISCUSSION_LIMIT_WORDS}</p>
        <OwnerFailure error={discuss.error} refused={NOT_A_PERSON} />
        <div className="dialog-actions">
          <button type="submit" className="btn btn--primary" disabled={discuss.isPending} aria-busy={discuss.isPending || undefined}>
            {discuss.isPending ? "Pending…" : change ? "Set the end" : "Start discussion"}
          </button>
          <button type="button" className="btn" onClick={onClose}>
            Cancel
          </button>
        </div>
        <p className="muted">Only here: a discussion starts or changes in the browser, where you are signed in. A terminal can only end one.</p>
      </form>
    </Dialog>
  );
}

/**
 * The time a discussion is judged at: the shared clock (it ticks every 30 s), and also the very instant it ends by its
 * time or by the owner's absence, so the page shows the end when it happens. This only re-renders: nothing here sends.
 */
export function useDiscussionNow(d: RoomDiscussion | undefined): number {
  const tick = useNow();
  const [at, setAt] = useState(0);
  const now = Math.max(tick, at);
  const next = discussionNextEnd(d, now);
  useEffect(() => {
    if (next === undefined) return;
    const t = setTimeout(() => setAt(serverNow()), Math.max(0, next - serverNow()) + 50);
    return () => clearTimeout(t);
  }, [next]);
  return now;
}

/**
 * Says when a discussion ends, by itself, through the app's one live region: the page notices the end of a lazily ended
 * discussion from the clock, so it tells a screen reader once, when the state changes while the room is open.
 */
function useAnnounceEnd(v: DiscussionView | undefined) {
  const announce = useAnnounce();
  const was = useRef(v?.on);
  useEffect(() => {
    if (was.current === true && v && !v.on) announce(v.words);
    was.current = v?.on;
  }, [v, announce]);
}

/**
 * The status button sits in the composer's form, so its dialogs are put in the page's body: a form inside a form is not
 * HTML, and the dialog's own form must stay its own.
 */
const layer = (node: ReactNode) => createPortal(node, document.body);

interface Props {
  room: string;
  discussion: RoomDiscussion | undefined;
  closed: boolean;
  paused: boolean;
}

function useCan({ closed, paused }: Pick<Props, "closed" | "paused">, v: DiscussionView | undefined) {
  const owner = useOwnerEnabled();
  const canWrite = owner && !closed;
  // A paused or closed room offers no start (the server refuses one with 409).
  return { canWrite, canStart: canWrite && !paused && !v?.on };
}

/** "Start a discussion…", for the room's actions row: only when one can start and none is on. */
export function StartDiscussion({ room, discussion, closed, paused }: Props) {
  const v = discussionView(discussion, useDiscussionNow(discussion));
  const { canStart } = useCan({ closed, paused }, v);
  const [open, setOpen] = useState(false);
  // An open dialog stays until it is closed, so a refusal (the room was paused meanwhile) is read where it was asked.
  if (!canStart && !open) return null;
  return (
    <>
      {canStart ? (
        <button type="button" className="btn" onClick={() => setOpen(true)}>
          Start a discussion…
        </button>
      ) : null}
      {open ? <DiscussDialog room={room} change={false} turnsUsed={0} onClose={() => setOpen(false)} /> : null}
    </>
  );
}

/**
 * The discussion's compact button, for the composer's row (always in view on a phone): its end and turns while one is
 * on, the reason once it ended. It opens the discussion's dialog: the full text and Change end… and End discussion, or
 * the reason and a new start.
 */
export function DiscussionStatus({ room, discussion, closed, paused }: Props) {
  const now = useDiscussionNow(discussion);
  const v = discussionView(discussion, now);
  const { canWrite, canStart } = useCan({ closed, paused }, v);
  const [dialog, setDialog] = useState<"details" | "start" | "change" | null>(null);
  const end = useOwnerAction(ownerActions.discuss, { done: () => "Discussion ended." });
  useAnnounceEnd(v);
  if (!v) return dialog === "start" ? layer(<DiscussDialog room={room} change={false} turnsUsed={0} onClose={() => setDialog(null)} />) : null;
  const { lead, rest, wide } = discussionLabel(v);
  return (
    <>
      <button
        type="button"
        className={`btn btn--small discussion-status${v.on ? " discussion-status--on" : ""}`}
        data-testid="discussion-state"
        data-discussion={v.on ? "on" : `ended-${v.reason}`}
        aria-haspopup="dialog"
        onClick={() => setDialog("details")}
      >
        <Glyph name={v.on ? "live" : "info"} />
        <span>
          <span className="discussion-status__lead">{lead} </span>
          <span className="discussion-status__rest">{rest}</span>
          {wide ? <span className="discussion-status__wide">{wide}</span> : null}
        </span>
      </button>
      {dialog === "details" ? layer(
        <Dialog title={v.on ? "Discussion on" : "Discussion ended"} onClose={() => setDialog(null)}>
          {v.on ? (
            <>
              <p className="discussion__head" data-testid="discussion-detail">
                {discussionOnWords(v).head}
              </p>
              <p>{discussionOnWords(v).detail}</p>
            </>
          ) : (
            <p className="discussion__head" data-testid="discussion-detail">
              {v.words}
            </p>
          )}
          <OwnerFailure error={end.error} refused={NOT_A_PERSON} />
          {canWrite && (v.on || canStart) ? (
            <div className="dialog-actions">
              {v.on ? (
                <>
                  <button type="button" className="btn" onClick={() => setDialog("change")}>
                    Change end…
                  </button>
                  <span className="room__tool">
                    <TwoStepButton label="End discussion" confirmLabel="Confirm end" describe="End the discussion" pending={end.isPending} onConfirm={() => end.mutate({ room, minutes: 0 })} />
                    <CopyAsCommand compact command={ownerCommand.endDiscussion(room)} />
                  </span>
                </>
              ) : (
                <button type="button" className="btn" onClick={() => setDialog("start")}>
                  Start a discussion…
                </button>
              )}
            </div>
          ) : null}
        </Dialog>,
      ) : dialog ? (
        layer(<DiscussDialog room={room} change={dialog === "change" && v.on} turnsUsed={v.turnsUsed} onClose={() => setDialog(null)} />)
      ) : null}
    </>
  );
}
