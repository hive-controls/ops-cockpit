// Small parts of the approval screens: the command box, the page's own countdown, and the machine's last-seen time.
import { useEffect, useRef, useState, type RefObject } from "react";
import { Time } from "../components/Time";
import type { Node } from "../generated/cockpitapi";
import { serverNow } from "../lib/time";
import { formatCountdown, printableAscii } from "./model";

/**
 * The whole command, never shortened, in a monospace box that wraps and never scrolls sideways, with its length. Each
 * space is its own element with a faint mark drawn by CSS as a background, so two spaces in a row or a space at the end
 * can be seen, while the text a screen reader reads or a copy takes is the command unchanged. `endRef` is an empty mark
 * after the last character: the card watches it to know the end of the command was on screen.
 */
export function CommandBox({ text, endRef, labelledBy }: { text: string; endRef?: RefObject<HTMLSpanElement | null>; labelledBy?: string }) {
  const parts = text.split(" ");
  return (
    <div className="cmd" role="group" aria-labelledby={labelledBy}>
      <code className="cmd__text">
        {parts.map((p, i) => (
          // The parts of one fixed string, in order: the index is their identity.
          <span key={i}>
            {i > 0 ? <span className="cmd__sp"> </span> : null}
            {p}
          </span>
        ))}
        <span ref={endRef} className="cmd__end" aria-hidden="true" />
      </code>
    </div>
  );
}

/** "1,024 characters": the command is printable ASCII, so characters and bytes are one count. */
export function CommandLength({ text }: { text: string }) {
  const n = text.length;
  return (
    <p className="muted">
      {new Intl.NumberFormat().format(n)} {n === 1 ? "character" : "characters"}
      {printableAscii(text) ? "" : " (it holds characters a machine never sends: do not approve it)"}
    </p>
  );
}

/** True once the element has been on screen at least once (it never goes back to false). */
export function useSeenOnce(ref: RefObject<Element | null>): boolean {
  const [seen, setSeen] = useState(false);
  useEffect(() => {
    if (seen) return;
    const el = ref.current;
    if (!el || typeof IntersectionObserver === "undefined") return;
    const io = new IntersectionObserver((entries) => {
      if (entries.some((e) => e.isIntersecting)) setSeen(true);
    });
    io.observe(el);
    return () => io.disconnect();
  }, [ref, seen]);
  return seen;
}

/** Milliseconds left until `end` (server time), ticking every second; onEnd runs once when it reaches zero. */
export function useCountdown(end: number | null, onEnd?: () => void): number | null {
  const [now, setNow] = useState(serverNow);
  const cb = useRef(onEnd);
  const fired = useRef<number | null>(null);
  useEffect(() => {
    cb.current = onEnd;
  });
  useEffect(() => {
    if (end === null) return;
    const t = setInterval(() => setNow(serverNow()), 1000);
    return () => clearInterval(t);
  }, [end]);
  const left = end === null ? null : end - now;
  useEffect(() => {
    if (left !== null && left <= 0 && fired.current !== end) {
      fired.current = end;
      cb.current?.();
    }
  }, [left, end]);
  return left;
}

/** "Expires in 4:59", counted in the page; the screen reader hears it only when asked (the timer is not a live region). */
export function Countdown({ left, ended }: { left: number | null; ended: string }) {
  if (left === null) return <p className="countdown">Expiry unknown</p>;
  if (left <= 0) return <p className="countdown countdown--ended">{ended}</p>;
  return (
    <p className="countdown">
      Expires in <span className="countdown__time">{formatCountdown(left)}</span>
    </p>
  );
}

/** "last seen 3 min ago" when the Fleet view knows this exact machine id (case kept); nothing otherwise. */
export function LastSeen({ machineId, nodes }: { machineId: string; nodes: Node[] | undefined }) {
  const n = nodes?.find((x) => x.machine_id === machineId);
  if (!n?.last_seen) return null;
  return (
    <span className="muted">
      last seen <Time iso={n.last_seen} suffix="ago" />
    </span>
  );
}
