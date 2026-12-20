// A room's timed discussion (contract 1.8, rooms.discussion): a bar under the room's header that says whether one is
// on, until when, when it ends unless the owner writes, and how many of its 60 turns are used; or why the last one
// ended. The owner starts one, changes its end or ends it here. Every request here is sent from a click: nothing in this
// file sends from a timer or an effect, because the server cannot tell a click from a timer and a discussion counts only
// while a person is here (the safety test in RoomsDiscussion.test.tsx fails if anything does).
import { useEffect, useId, useRef, useState } from "react";
import { ownerActions } from "../api/rooms";
import { Dialog } from "../components/Dialog";
import { Glyph } from "../components/Icon";
import { useAnnounce } from "../components/LiveRegion";
import { useNow } from "../lib/time";
import type { RoomDiscussion } from "../generated/cockpitapi";
import {
  DEFAULT_DISCUSSION_MINUTES,
  DISCUSSION_LIMIT_WORDS,
  DISCUSSION_MINUTES,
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

export function DiscussionBar({ room, discussion, closed, paused }: { room: string; discussion: RoomDiscussion | undefined; closed: boolean; paused: boolean }) {
  const owner = useOwnerEnabled();
  const now = useNow();
  const v = discussionView(discussion, now);
  const [dialog, setDialog] = useState<"start" | "change" | null>(null);
  const end = useOwnerAction(ownerActions.discuss, { done: () => "Discussion ended." });
  useAnnounceEnd(v);
  const canWrite = owner && !closed;
  // A paused or closed room offers no start (the server refuses one with 409).
  const canStart = canWrite && !paused && !v?.on;
  // An open dialog stays until it is closed, so a refusal (the room was paused meanwhile) is read where it was asked.
  if (!v && !canStart && !dialog) return null;
  return (
    <section className={`discussion${v?.on ? " discussion--on" : ""}`} aria-label="Discussion" data-discussion={v ? (v.on ? "on" : `ended-${v.reason}`) : "none"} data-owner-region>
      {v?.on ? (
        <div className="discussion__text">
          <p className="discussion__head" data-testid="discussion-state">
            <Glyph name="live" /> {discussionOnWords(v).head}
          </p>
          <p className="muted">{discussionOnWords(v).detail}</p>
        </div>
      ) : v ? (
        <p className="discussion__text muted" data-testid="discussion-state">
          <Glyph name="info" /> {v.words}
        </p>
      ) : null}
      {canWrite ? (
        <div className="discussion__actions">
          {v?.on ? (
            <>
              <button type="button" className="btn" onClick={() => setDialog("change")}>
                Change end…
              </button>
              <span className="room__tool">
                <TwoStepButton label="End discussion" confirmLabel="Confirm end" describe="End the discussion" pending={end.isPending} onConfirm={() => end.mutate({ room, minutes: 0 })} />
                <CopyAsCommand compact command={ownerCommand.endDiscussion(room)} />
              </span>
            </>
          ) : canStart ? (
            <button type="button" className="btn" onClick={() => setDialog("start")}>
              Start a discussion…
            </button>
          ) : null}
        </div>
      ) : null}
      <OwnerFailure error={end.error} refused={NOT_A_PERSON} />
      {dialog ? <DiscussDialog room={room} change={dialog === "change" && !!v?.on} turnsUsed={v?.turnsUsed ?? 0} onClose={() => setDialog(null)} /> : null}
    </section>
  );
}
