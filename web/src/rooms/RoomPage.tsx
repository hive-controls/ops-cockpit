// One room: its header and owner controls, the briefing, the transcript with
// the prompts inline, the prompt navigator and the composer. Opening a room only
// ever reads (CR-1): nothing here calls a route that moves a seat's cursor.
import { useCallback, useEffect, useId, useMemo, useRef, useState, type RefObject } from "react";
import { Link, useLocation } from "wouter";
import { ownerActions } from "../api/rooms";
import { BodyText } from "../components/BodyText";
import { Chip, EvidenceChip } from "../components/Chip";
import { DataState } from "../components/DataState";
import { ErrorState } from "../components/states";
import { Glyph } from "../components/Icon";
import { useAnnounce } from "../components/LiveRegion";
import { OperatorText } from "../components/OperatorText";
import { StatusBanner } from "../components/StatusBanner";
import { Time } from "../components/Time";
import { PromptBudget, type RoomBrief, type RoomDetailResponse, type SeatInfo } from "../generated/cockpitapi";
import { clip, operatorText } from "../lib/text";
import { useCssHeight } from "../lib/useCssHeight";
import { CloseRoomDialog } from "./dialogs";
import { Composer, type ComposerHandle } from "./Composer";
import { discussionOn, promptViews, promptsWords, roomHref, roomStateView, turnLimit, viewIsDefault, ownerCommand, waitingReason, type PromptView, type RoomsParams } from "./model";
import { CopyAsCommand, OwnerFailure, PendingButton, useInvitesEnabled, useOwnerAction, useOwnerEnabled, useRoomFeatures } from "./owner";
import { DiscussionStatus, StartDiscussion, useDiscussionNow } from "./Discussion";
import { TranscriptItems, type TranscriptShared } from "./Transcript";
import { useTranscript } from "./useTranscript";
import { showingLine } from "./items";

const NO_SEATS: readonly SeatInfo[] = [];

// ---- header controls -------------------------------------------------------------------------------------------------------

/** The popover mounts each time it opens, so its number is read from the room then and never carried over from an earlier look. */
function BudgetPopover({ id, roomId, budget, buttonRef, onClose }: { id: string; roomId: string; budget: number | undefined; buttonRef: RefObject<HTMLButtonElement | null>; onClose: () => void }) {
  // With no budget reported it starts empty rather than claiming a default.
  const [value, setValue] = useState(budget === undefined ? "" : String(budget));
  const set = useOwnerAction(ownerActions.setBudget, { done: (_r, v) => `Seat turns set to ${v.budget}.` });
  const RoomMaxTurnBudget = turnLimit(useInvitesEnabled());
  const n = Number(value);
  const valid = value.trim() !== "" && Number.isInteger(n) && n >= 0 && n <= RoomMaxTurnBudget;
  return (
    // Esc closes the popover and gives focus back to its button.
    // eslint-disable-next-line jsx-a11y/no-noninteractive-element-interactions
    <div
      id={id}
      className="popover popover--left"
      role="group"
      aria-label="Seat turns"
      onKeyDown={(ev) => {
        if (ev.key === "Escape") {
          ev.preventDefault();
          ev.stopPropagation();
          onClose();
          buttonRef.current?.focus();
        }
      }}
    >
      <p>Seats may start this many turns on their own after each message from you (0 to {RoomMaxTurnBudget}). Setting it applies at once and counts from zero again.</p>
      <div className="field">
        <label htmlFor={`${id}-n`}>Seat turns</label>
        <input id={`${id}-n`} type="number" min={0} max={RoomMaxTurnBudget} step={1} inputMode="numeric" value={value} aria-invalid={!valid || undefined} onChange={(ev) => setValue(ev.target.value)} />
      </div>
      <OwnerFailure error={set.error} />
      <div className="dialog-actions">
        <PendingButton pending={set.isPending} className="btn btn--primary" disabled={!valid} onClick={() => set.mutate({ room: roomId, budget: n }, { onSuccess: onClose })}>
          Apply
        </PendingButton>
        <button type="button" className="btn" onClick={onClose}>
          Cancel
        </button>
        <CopyAsCommand command={ownerCommand.setBudget(roomId, valid ? n : undefined)} />
      </div>
    </div>
  );
}

function BudgetControl({ roomId, budget, used, open, onOpen, buttonRef }: { roomId: string; budget: number | undefined; used: number | undefined; open: boolean; onOpen: (o: boolean) => void; buttonRef: RefObject<HTMLButtonElement | null> }) {
  const owner = useOwnerEnabled();
  const id = useId();
  const left = budget !== undefined && used !== undefined ? Math.max(0, budget - used) : undefined;
  const words = budget === undefined ? "Seat turns: not reported" : left === undefined ? `Seat turns: up to ${budget}` : `Seat turns ${left} of ${budget} left`;
  if (!owner) return <span className="budget" title="How many turns seats may start on their own after each message from you">{words}</span>;
  return (
    <div className="popover-host budget">
      <button ref={buttonRef} type="button" className="btn" aria-expanded={open} aria-controls={id} onClick={() => onOpen(!open)}>
        {words} <span aria-hidden="true">▾</span>
      </button>
      {open ? <BudgetPopover id={id} roomId={roomId} budget={budget} buttonRef={buttonRef} onClose={() => onOpen(false)} /> : null}
    </div>
  );
}

function Briefing({ brief, closed, open, onToggle, summaryRef }: { brief: RoomBrief | undefined; closed: boolean; open: boolean; onToggle: (o: boolean) => void; summaryRef: RefObject<HTMLElement | null> }) {
  const text = brief?.summary?.trim() ?? "";
  if (!text) {
    return (
      <p className="briefing briefing--none" data-region="briefing">
        <span className="briefing__label">{closed ? "Final briefing" : "Briefing"}</span> <span className="muted">None yet. A seat writes the briefing; it shows here as one line.</span>
      </p>
    );
  }
  const since = brief?.messages_since ?? 0;
  return (
    <details
      className="briefing"
      open={open}
      data-region="briefing"
      onToggle={(e) => {
        if ((e.currentTarget as HTMLDetailsElement).open !== open) onToggle((e.currentTarget as HTMLDetailsElement).open);
      }}
    >
      <summary ref={summaryRef}>
        <span className="briefing__label">{closed ? "Final briefing" : "Briefing"}</span>
        <span className="briefing__line">“{clip(text, 140)}”</span>
        <span className="muted briefing__when">
          {brief?.updated_at ? (
            <>
              as of <Time iso={brief.updated_at} />
            </>
          ) : null}
          {since > 0 ? ` · ${since} new` : ""}
        </span>
      </summary>
      <div className="briefing__body">
        <BodyText text={text} label="Briefing" collapseAt={30} collapseChars={4000} />
        {brief?.author ? (
          <p className="muted">
            Written by <OperatorText value={`@${brief.author}`} max={40} />
            {brief.seq ? ` after message #${brief.seq}` : ""}.
          </p>
        ) : null}
      </div>
    </details>
  );
}

function FilterBar({ view, roomId, members, shown, loaded }: { view: RoomsParams; roomId: string; members: readonly SeatInfo[]; shown: number; loaded: number }) {
  const [, navigate] = useLocation();
  const { alias: aliases } = useRoomFeatures();
  const id = useId();
  const go = (next: Partial<RoomsParams>) => navigate(roomHref(roomId, { ...view, ...next }), { replace: true });
  return (
    <form className="filters" aria-label="Transcript filters" onSubmit={(e) => e.preventDefault()}>
      <label className="choice" htmlFor={`${id}-owner`}>
        <input id={`${id}-owner`} type="checkbox" checked={view.ownerOnly} onChange={(e) => go({ ownerOnly: e.target.checked })} />
        Only messages to or from you
      </label>
      <label className="choice" htmlFor={`${id}-turns`}>
        <input id={`${id}-turns`} type="checkbox" checked={view.hideTurns} onChange={(e) => go({ hideTurns: e.target.checked })} />
        Hide turn lines
      </label>
      <div className="field field--inline">
        <label htmlFor={`${id}-seat`}>Seat</label>
        <select id={`${id}-seat`} value={view.seat} onChange={(e) => go({ seat: e.target.value })}>
          <option value="">All seats</option>
          {members.map((m) => (
            <option key={m.handle} value={m.handle}>
              @{m.handle}
              {aliases && m.alias ? ` (${operatorText(m.alias, 40).shown})` : ""}
            </option>
          ))}
        </select>
      </div>
      <span className="muted" data-testid="showing">
        {showingLine(shown, loaded)}
      </span>
      {!viewIsDefault(view) ? (
        <button type="button" className="btn btn--quiet" onClick={() => go({ ownerOnly: false, hideTurns: false, seat: "" })}>
          Clear filters
        </button>
      ) : null}
    </form>
  );
}

// ---- the page --------------------------------------------------------------------------------------------------------------------

export interface RoomBodyHandle {
  composer: RefObject<ComposerHandle | null>;
  briefing: () => void;
  nextPrompt: (dir: 1 | -1) => void;
  answerFirst: () => void;
}

export function RoomBody({
  id,
  detail,
  view,
  controlRef,
}: {
  id: string;
  detail: RoomDetailResponse;
  view: RoomsParams;
  /** The keyboard shortcuts reach the page through this. */
  controlRef: RefObject<RoomBodyHandle | null>;
}) {
  const owner = useOwnerEnabled();
  const features = useRoomFeatures();
  const announce = useAnnounce();
  const room = detail.room;
  const now = useDiscussionNow(room.discussion);
  const st = roomStateView(room);
  const closed = st.kind === "closed";
  const paused = st.kind === "paused";
  const members = detail.members ?? room.members ?? NO_SEATS;
  const name = room.name || room.id;
  const reason = waitingReason(room);

  const tx = useTranscript(id, detail, view);
  const composer = useRef<ComposerHandle>(null);
  const budgetBtn = useRef<HTMLButtonElement>(null);
  const barRef = useRef<HTMLElement>(null);
  const titleRef = useRef<HTMLDivElement>(null);
  // What sticks under the shell's header: the whole bar on a wide screen, only the name and state line on a phone
  // (there the bar has no box of its own). A jump target keeps clear of both through --room-sticky.
  useCssHeight("--room-sticky", () => (barRef.current && getComputedStyle(barRef.current).display === "contents" ? titleRef.current : barRef.current), () => [barRef.current, titleRef.current], true);
  const briefingSummary = useRef<HTMLElement>(null);
  const [budgetOpen, setBudgetOpen] = useState(false);
  const [briefOpen, setBriefOpen] = useState(false);
  const [closing, setClosing] = useState(false);
  const pause = useOwnerAction(ownerActions.pause, { done: (_r, v) => (v.on ? "Room paused." : "Room resumed.") });
  const invites = useInvitesEnabled();
  const takeLead = useOwnerAction(ownerActions.setLead, { done: () => "You lead the room now." });

  const memberMap = useMemo(() => new Map(members.map((m) => [m.handle.toLowerCase(), m])), [members]);
  const prompts = useMemo(() => promptViews(detail.prompts, tx.seqOfTurn), [detail.prompts, tx.seqOfTurn]);
  const budgetPrompt = (detail.prompts ?? []).find((p) => p.kind === PromptBudget);

  const reply = useCallback((handle: string) => composer.current?.reply(handle), []);
  const jump = useCallback((seq: number) => void tx.jumpToSeq(seq), [tx.jumpToSeq]); // eslint-disable-line react-hooks/exhaustive-deps
  const shared = useMemo<TranscriptShared>(() => ({ roomId: id, jump, reply, closed, paused }), [id, jump, reply, closed, paused]);

  // ---- prompts: the navigator and the shortcuts ------------------------------------------------------------------------
  const cursor = useRef(-1);
  const focusPrompt = useCallback(
    async (pv: PromptView) => {
      const p = pv.prompt;
      if (p.kind === PromptBudget) {
        budgetBtn.current?.focus();
        return;
      }
      if (p.kind === "ask" && p.seq) await tx.jumpToSeq(p.seq);
      const sel = p.kind === "ask" ? `[data-prompt-seq="${p.seq}"] [data-prompt-action]` : `[data-turn-id="${p.turn_id}"] [data-prompt-action]`;
      for (let i = 0; i < 20; i++) {
        const el = document.querySelector<HTMLElement>(sel);
        if (el) {
          el.focus();
          el.scrollIntoView?.({ block: "center" });
          return;
        }
        await new Promise((r) => setTimeout(r, 25));
      }
    },
    [tx],
  );
  const step = useCallback(
    (dir: 1 | -1) => {
      const n = prompts.length;
      if (n === 0) return;
      const idx = cursor.current < 0 ? (dir > 0 ? 0 : n - 1) : (cursor.current + dir + n) % n;
      cursor.current = idx;
      const pv = prompts[idx]!;
      announce(`Prompt ${idx + 1} of ${n}: ${pv.words}`);
      void focusPrompt(pv);
    },
    [prompts, announce, focusPrompt],
  );
  const handle: RoomBodyHandle = {
    composer,
    briefing: () => {
      setBriefOpen(true);
      briefingSummary.current?.focus();
    },
    nextPrompt: step,
    answerFirst: () => {
      const first = prompts.find((p) => p.prompt.kind === "ask");
      if (first?.prompt.seat) reply(first.prompt.seat);
    },
  };
  useEffect(() => {
    controlRef.current = handle;
    return () => {
      controlRef.current = null;
    };
  });

  const toolbar = (
    <div className="room__tools">
      {owner && !closed ? (
        <>
          <span className="room__tool">
            <PendingButton pending={pause.isPending} onClick={() => pause.mutate({ room: id, on: !paused })}>
              {paused ? "Resume room" : "Pause room"}
            </PendingButton>
            <CopyAsCommand compact command={ownerCommand.pause(id, !paused)} />
          </span>
          {invites && room.lead ? (
            <span className="room__tool">
              <PendingButton pending={takeLead.isPending} onClick={() => takeLead.mutate({ room: id })}>
                Take the lead
              </PendingButton>
              <CopyAsCommand compact command={ownerCommand.setLead(id)} />
            </span>
          ) : null}
          {features.discussion ? <StartDiscussion room={id} discussion={room.discussion} closed={closed} paused={paused} /> : null}
          <button type="button" className="btn" onClick={() => setClosing(true)}>
            Close room…
          </button>
        </>
      ) : null}
    </div>
  );

  // The discussion's one control: next to Send, where a phone keeps it in view (or under the note when there is no composer).
  const discussionStatus = features.discussion && room.discussion ? <DiscussionStatus room={id} discussion={room.discussion} closed={closed} paused={paused} /> : null;

  return (
    <div className="room" data-room={id}>
      <header ref={barRef} className="room__bar" data-owner-region>
        <div ref={titleRef} className="room__title">
          <h1 tabIndex={-1} data-route-heading data-owner-home className="room__name">
            <OperatorText value={name} max={80} />
          </h1>
          {st.kind === "not-reported" ? <EvidenceChip kind="not-reported">State not reported</EvidenceChip> : <Chip tone={st.tone} glyph={st.glyph}>{st.kind === "unrecognised" ? `Unrecognized state: ${st.raw ?? ""}` : st.word}</Chip>}
          {invites ? (
            <span className="room__lead" data-testid="room-lead">
              {room.lead ? <>Lead <OperatorText value={`@${room.lead}`} max={40} /></> : "You lead"}
            </span>
          ) : null}
          <Link href={roomHref(id, { ...view, seats: !view.seats })} className="btn room__seatslink" aria-pressed={view.seats} data-seats-link>
            Seats ({members.length})
          </Link>
        </div>
        <div className="room__controls">
          {!closed ? <BudgetControl roomId={id} budget={detail.turn_budget} used={detail.turns_used} open={budgetOpen} onOpen={setBudgetOpen} buttonRef={budgetBtn} /> : null}
          {toolbar}
        </div>
      </header>
      <div className="room__head">
        {room.purpose ? (
          <p className="room__purpose">
            <OperatorText value={room.purpose} max={300} />
          </p>
        ) : null}
        {reason && !closed ? (
          <p className="room__reason">
            <Glyph name="warn" /> <OperatorText value={reason} max={400} />
          </p>
        ) : null}
        <OwnerFailure error={pause.error ?? takeLead.error} />
      </div>

      {paused && !closed ? (
        <StatusBanner tone="warn" glyph="paused">
          Paused — no turns will start. Messages are still recorded.
        </StatusBanner>
      ) : null}
      {closed ? (
        <StatusBanner tone="info" glyph="lock">
          This room is closed. The transcript and the latest briefing stay readable; nothing more can be added.
        </StatusBanner>
      ) : null}
      {budgetPrompt && !closed ? (
        <StatusBanner
          tone="warn"
          glyph="warn"
          actions={
            owner ? (
              <button type="button" className="btn" data-prompt-action onClick={() => { setBudgetOpen(true); budgetBtn.current?.focus(); }}>
                Set seat turns
              </button>
            ) : undefined
          }
        >
          Write a message to start again, or raise the limit.
        </StatusBanner>
      ) : null}

      <Briefing brief={detail.brief} closed={closed} open={briefOpen} onToggle={setBriefOpen} summaryRef={briefingSummary} />

      <div className="jump" role="group" aria-label="Jump to">
        <span className="muted">Jump to</span>
        <button type="button" className="btn btn--quiet" onClick={() => { setBriefOpen(true); briefingSummary.current?.focus(); }}>
          Briefing
        </button>
        <button type="button" className="btn btn--quiet" disabled={tx.firstUnreadSeq === undefined} onClick={tx.jumpToFirstUnread}>
          First unread
        </button>
        <button type="button" className="btn btn--quiet" disabled={prompts.length === 0} aria-label="Jump to next prompt" onClick={() => step(1)}>
          Next prompt
        </button>
        <button type="button" className="btn btn--quiet" onClick={tx.jumpLatest}>
          Latest
        </button>
      </div>

      <FilterBar view={view} roomId={id} members={members} shown={tx.shown} loaded={tx.messages.length} />

      <section className="transcript" aria-label="Transcript" data-region="transcript" tabIndex={-1}>
        <DataState
          query={tx.query}
          what="the transcript"
          verb="read this room"
          isEmpty={(d) => d.messages.length === 0}
          empty={<p className="state state--empty">{closed ? "No message was written in this room." : paused ? "No messages yet. No turn starts while the room is paused." : "No messages yet. A turn starts only on a mention or when you start one."}</p>}
        >
          {() => (
            <>
              {tx.hasMoreBefore ? (
                <p className="load-older">
                  <button type="button" className="btn" disabled={tx.loadingEarlier} onClick={() => void tx.loadEarlier()}>
                    {tx.loadingEarlier ? "Loading…" : "Load earlier messages"}
                  </button>
                  <span className="muted">Showing from message #{tx.messages[0]?.seq}; earlier ones remain.</span>
                </p>
              ) : (
                <p className="muted transcript__start">This is the start of the room.</p>
              )}
              {tx.earlierError ? <ErrorState inline what="earlier messages" error={tx.earlierError} lastLoadedAt={undefined} onRetry={() => void tx.loadEarlier()} /> : null}
              {tx.notLoaded !== undefined ? (
                <p className="muted" role="status">
                  #{tx.notLoaded} is older than what is loaded. Load earlier messages to reach it.
                </p>
              ) : null}
              {tx.items.length === 0 ? (
                <p className="state state--empty">No loaded message matches these filters. Clear them to see the transcript.</p>
              ) : (
                <TranscriptItems items={tx.items} shared={shared} members={memberMap} turnOf={tx.turnOf} waitingTurns={tx.waitingTurns} waitingAsks={tx.waitingAsks} />
              )}
            </>
          )}
        </DataState>
      </section>

      <div className="dock">
        {tx.unseen > 0 ? (
          <button type="button" className="btn btn--primary dock__new" onClick={tx.jumpLatest}>
            {tx.unseen === 1 ? "1 new message" : `${tx.unseen} new messages`} <span aria-hidden="true">↓</span>
          </button>
        ) : null}
        {prompts.length > 0 || owner ? (
          <div className="navigator" role="group" aria-label="Prompts waiting for you">
            <button type="button" className="btn btn--icon" disabled={prompts.length === 0} aria-label="Previous prompt" onClick={() => step(-1)}>
              <span aria-hidden="true">↑</span>
            </button>
            <button type="button" className="btn btn--icon" disabled={prompts.length === 0} aria-label="Next prompt" onClick={() => step(1)}>
              <span aria-hidden="true">↓</span>
            </button>
            <span className="navigator__words" data-testid="prompts-words">
              {promptsWords(prompts.length)}
            </span>
          </div>
        ) : null}
        {closed ? (
          <p className="dock__note" data-region="composer" tabIndex={-1}>
            <Glyph name="lock" /> This room is closed, so it takes no new messages.
          </p>
        ) : !owner ? (
          <p className="dock__note" data-region="composer" tabIndex={-1}>
            <Glyph name="info" /> Writing to a room needs room controls, which this server does not offer.
          </p>
        ) : (
          <Composer
            ref={composer}
            key={id}
            roomId={id}
            members={members}
            budget={detail.turn_budget}
            used={detail.turns_used}
            paused={paused}
            all={features.all}
            alias={features.alias}
            discussion={features.discussion && discussionOn(room.discussion, now)}
            aside={discussionStatus}
            onSent={tx.jumpLatest}
          />
        )}
        {(closed || !owner) && discussionStatus ? <div className="dock__status">{discussionStatus}</div> : null}
      </div>

      {closing ? <CloseRoomDialog room={id} name={name} onClose={() => setClosing(false)} onDone={() => setClosing(false)} /> : null}
    </div>
  );
}
