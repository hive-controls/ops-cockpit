// The composer: states its effect before it sends (D-f), suggests the room's
// seats after "@", counts bytes against the 16 KiB limit, and keeps the draft
// in memory while the page lives. A draft is never written to storage, and a
// live refetch never touches it. A send is retried with the same idempotency id
// until the text changes, so a repeat after a lost answer cannot post twice.
import { useEffect, useId, useImperativeHandle, useMemo, useRef, useState, type KeyboardEvent, type ReactNode, type Ref } from "react";
import { ownerActions } from "../api/rooms";
import { Glyph } from "../components/Icon";
import { useAnnounce } from "../components/LiveRegion";
import { OperatorText } from "../components/OperatorText";
import type { SeatInfo } from "../generated/cockpitapi";
import { operatorText } from "../lib/text";
import { CopyAsCommand, OwnerFailure, useOwnerAction } from "./owner";
import { MESSAGE_LIMIT_BYTES, effectLine, formatKiB, mentionAtCaret, overMessageLimit, ownerCommand, suggestMentions, utf8Bytes } from "./model";

/** Drafts by room, for the life of the page only: a room left and reopened keeps what was typed (and never touches storage). */
const drafts = new Map<string, string>();
/** The idempotency id of the draft being sent, and the text it belongs to. */
const sendIds = new Map<string, { id: string; text: string }>();

/** For tests: what was typed and what was being sent lives for the page, so a test starts from nothing. */
export function resetComposerMemory(): void {
  drafts.clear();
  sendIds.clear();
}

export interface ComposerHandle {
  focus: () => void;
  /** Starts a reply: puts "@handle " in the box (once) and focuses it. */
  reply: (handle: string) => void;
}

export function Composer({
  roomId,
  members,
  budget,
  used,
  paused,
  all = false,
  alias = false,
  discussion = false,
  aside,
  ref,
  onSent,
}: {
  roomId: string;
  members: readonly SeatInfo[];
  budget: number | undefined;
  used: number | undefined;
  paused: boolean;
  /** Contract 1.8: the server takes the owner's @all, shows shown names, and has a discussion on in this room now. */
  all?: boolean;
  alias?: boolean;
  discussion?: boolean;
  /** Shown at the end of the Send row (the discussion's control), where a phone keeps it in view. */
  aside?: ReactNode;
  ref?: Ref<ComposerHandle>;
  onSent: () => void;
}) {
  const announce = useAnnounce();
  const area = useRef<HTMLTextAreaElement>(null);
  const [text, setTextState] = useState(() => drafts.get(roomId) ?? "");
  const [caret, setCaret] = useState(0);
  const [active, setActive] = useState(0);
  const [dismissedAt, setDismissedAt] = useState<number | null>(null);
  const ids = { box: useId(), effect: useId(), size: useId(), list: useId() };
  const setText = (t: string) => {
    drafts.set(roomId, t);
    setTextState(t);
  };

  // What was sent is forgotten where the call resolves, not in a callback of this component: a person who switched rooms
  // while it was in flight unmounted it, and a callback of an unmounted component never runs, which left the sent text in
  // the box of the room they came back to (and a changed text would then have been posted twice).
  const send = useOwnerAction(
    (v: { room: string; text: string; id: string }) =>
      ownerActions.send(v).then((r) => {
        if (sendIds.get(v.room)?.id === v.id) sendIds.delete(v.room);
        if (drafts.get(v.room) === v.text) drafts.delete(v.room);
        return r;
      }),
    { done: () => "Message sent." },
  );

  useImperativeHandle(
    ref,
    () => ({
      focus: () => area.current?.focus(),
      reply: (handle: string) => {
        const mention = `@${handle} `;
        const cur = drafts.get(roomId) ?? "";
        const next = cur.includes(mention) ? cur : cur === "" ? mention : `${cur}${cur.endsWith(" ") || cur.endsWith("\n") ? "" : " "}${mention}`;
        setText(next);
        const el = area.current;
        if (el) {
          el.focus();
          requestAnimationFrame(() => el.setSelectionRange(next.length, next.length));
        }
      },
    }),
    // eslint-disable-next-line react-hooks/exhaustive-deps -- setText only writes the draft map and state
    [roomId],
  );

  const effect = useMemo(() => effectLine({ text, members, budget, used, paused, all, alias, discussion }), [text, members, budget, used, paused, all, alias, discussion]);
  const bytes = utf8Bytes(text);
  const over = overMessageLimit(text);
  const nearLimit = bytes > MESSAGE_LIMIT_BYTES * 0.8;

  const mention = mentionAtCaret(text, caret);
  const options = mention && dismissedAt !== mention.start ? suggestMentions(members, mention.query, 6, alias) : [];
  const open = options.length > 0;
  const activeIndex = Math.min(active, Math.max(0, options.length - 1));

  const pick = (s: SeatInfo) => {
    if (!mention) return;
    const next = `${text.slice(0, mention.start)}@${s.handle} ${text.slice(caret)}`;
    const pos = mention.start + s.handle.length + 2;
    setText(next);
    setCaret(pos);
    requestAnimationFrame(() => {
      area.current?.focus();
      area.current?.setSelectionRange(pos, pos);
    });
  };

  const submit = () => {
    const trimmed = text.trim();
    if (trimmed === "" || over || send.isPending) return;
    // The same text is the same send: a retry after a failure or a lost answer carries the id it had.
    let held = sendIds.get(roomId);
    if (!held || held.text !== text) sendIds.set(roomId, (held = { id: crypto.randomUUID(), text }));
    send.mutate(
      { room: roomId, text, id: held.id },
      {
        onSuccess: () => {
          if (drafts.get(roomId) !== undefined) return; // edited while it was going: that is a new draft, keep it
          setTextState("");
          setCaret(0);
          onSent();
          area.current?.focus();
        },
      },
    );
  };

  const onKeyDown = (e: KeyboardEvent<HTMLTextAreaElement>) => {
    if (open) {
      if (e.key === "ArrowDown" || e.key === "ArrowUp") {
        e.preventDefault();
        setActive((activeIndex + (e.key === "ArrowDown" ? 1 : options.length - 1)) % options.length);
        return;
      }
      if ((e.key === "Enter" || e.key === "Tab") && !e.ctrlKey && !e.metaKey && !e.shiftKey) {
        e.preventDefault();
        pick(options[activeIndex]!);
        return;
      }
      if (e.key === "Escape") {
        e.preventDefault();
        e.stopPropagation();
        if (mention) setDismissedAt(mention.start);
        return;
      }
    }
    if (e.key === "Enter" && (e.ctrlKey || e.metaKey)) {
      e.preventDefault();
      submit();
    }
  };

  // The effect line is a status the sender reads before sending; it is not announced as it changes while typing.
  useEffect(() => {
    if (send.isError) announce("The message was not sent.");
  }, [send.isError, announce]);

  return (
    <form
      className="composer"
      aria-label="Write to the room"
      data-region="composer"
      onSubmit={(e) => {
        e.preventDefault();
        submit();
      }}
    >
      <label htmlFor={ids.box} className="composer__label">
        Message to the room
      </label>
      <div className="composer__box">
        <textarea
          ref={area}
          id={ids.box}
          className="composer__input"
          rows={3}
          value={text}
          role="combobox"
          aria-expanded={open}
          aria-controls={open ? ids.list : undefined}
          aria-autocomplete="list"
          aria-activedescendant={open ? `${ids.list}-${activeIndex}` : undefined}
          aria-describedby={`${ids.effect} ${ids.size}`}
          aria-invalid={over || undefined}
          placeholder="Write a message. @ mentions a seat."
          onChange={(e) => {
            setText(e.target.value);
            setCaret(e.target.selectionStart);
            setActive(0);
            setDismissedAt(null);
          }}
          onSelect={(e) => setCaret(e.currentTarget.selectionStart)}
          onKeyDown={onKeyDown}
        />
        {open ? (
          <ul id={ids.list} role="listbox" aria-label="Seats in this room" className="composer__options">
            {options.map((s, i) => (
              // Mouse and touch pick a suggestion; the keyboard path is the arrow keys and Enter on the text box.
              <li
                key={s.handle}
                id={`${ids.list}-${i}`}
                role="option"
                aria-selected={i === activeIndex}
                className={i === activeIndex ? "is-active" : undefined}
                onMouseDown={(e) => {
                  e.preventDefault();
                  pick(s);
                }}
              >
                <OperatorText value={`@${s.handle}`} max={40} /> {alias && s.alias ? <span className="muted">(shown as {operatorText(s.alias, 40).shown})</span> : null} {s.model ? <span className="muted">{s.model}</span> : null}
              </li>
            ))}
          </ul>
        ) : null}
      </div>
      <p id={ids.effect} className="composer__effect" data-testid="composer-effect">
        <Glyph name="derived" /> <span className="visually-hidden">What sending does: </span>
        {effect.text}
      </p>
      <p id={ids.size} className={`composer__size${over ? " composer__size--over" : ""}`}>
        {over ? (
          <>
            <Glyph name="error" /> Too long: {formatKiB(bytes)} of {formatKiB(MESSAGE_LIMIT_BYTES)}. Shorten it by {formatKiB(bytes - MESSAGE_LIMIT_BYTES)}.
          </>
        ) : nearLimit ? (
          <>
            {formatKiB(bytes)} of {formatKiB(MESSAGE_LIMIT_BYTES)}
          </>
        ) : (
          <span className="visually-hidden">
            {formatKiB(bytes)} of {formatKiB(MESSAGE_LIMIT_BYTES)}
          </span>
        )}
      </p>
      <OwnerFailure error={send.error} />
      <div className="composer__actions">
        <button type="submit" className="btn btn--primary" disabled={text.trim() === "" || over || send.isPending} aria-busy={send.isPending || undefined} aria-keyshortcuts="Control+Enter Meta+Enter">
          {send.isPending ? "Pending…" : send.isError ? "Try again" : "Send"}
        </button>
        <span className="muted">Ctrl or Cmd + Enter sends.</span>
        <CopyAsCommand compact command={ownerCommand.send(roomId, text.trim() || undefined)} />
        {aside ? <span className="composer__aside">{aside}</span> : null}
      </div>
    </form>
  );
}
