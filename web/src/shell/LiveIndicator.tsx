import { useState } from "react";
import { useQueryClient } from "@tanstack/react-query";
import { Chip } from "../components/Chip";
import { ClockTime } from "../components/Time";
import { useSessionExpired } from "../api/authGate";
import { stateWord, useLive } from "../live/LiveProvider";
import type { LiveCause, LiveSnapshot } from "../live/liveStream";

const CAUSE: Record<LiveCause, string> = {
  "not-offered": "This server does not offer live updates (stream.typed is not advertised).",
  "no-ping": "Nothing arrived from the stream within twice its heartbeat interval.",
  "stream-error": "The server is reachable, but its event stream is not delivering.",
  "session-expired": "The session ended; sign in again to resume.",
  unreachable: "The server cannot be reached at all.",
};

export function shortWord(s: LiveSnapshot): string {
  return s.state === "paused" ? "Paused" : stateWord(s);
}

/**
 * The chip's word for each state, kept beside the shown word as unseen spares, so the chip is as wide as the widest and
 * the header's rows never depend on which one it shows. A state added to LiveState without a word here does not compile;
 * the shown word is always shortWord's, whatever this list says (a unit test holds the two equal).
 */
export const SHORT_WORDS: Record<LiveSnapshot["state"], string> = { live: "Live", connecting: "Connecting", offline: "Offline", paused: "Paused" };

/** Header indicator: glyph and word, with a popover of detail and Reconnect now. */
export function LiveIndicator() {
  const live = useLive();
  const qc = useQueryClient();
  const [open, setOpen] = useState(false);
  const expired = useSessionExpired();
  const s = live.snapshot;
  // With no session there is no stream to report: while the gate is open the header says nothing of it.
  if (expired) return null;
  const tone = s.state === "live" ? "live" : s.state === "connecting" ? "armed" : s.state === "paused" ? "inert" : "danger";
  const glyph = s.state === "live" ? "live" : s.state === "connecting" ? "connecting" : s.state === "paused" ? "paused" : "offline";
  const active = qc.getQueryCache().findAll({ type: "active" });
  const word = shortWord(s);
  return (
    <div className="popover-host">
      <button type="button" className="btn btn--quiet live-indicator" aria-expanded={open} aria-controls="live-popover" onClick={() => setOpen((o) => !o)}>
        <Chip tone={tone} glyph={glyph}>
          <span className="live-word">
            <span className="live-word__now">{word}</span>
            {Object.values(SHORT_WORDS)
              .filter((w) => w !== word)
              .map((w) => (
                <span key={w} className="live-word__spare" aria-hidden="true">
                  {w}
                </span>
              ))}
          </span>
        </Chip>
        <span className="visually-hidden"> — details</span>
      </button>
      {open ? (
        <div id="live-popover" className="popover" role="group" aria-label="Live updates">
          <dl>
            <dt>State</dt>
            <dd>{stateWord(s)}</dd>
            {s.cause ? (
              <>
                <dt>Cause</dt>
                <dd>{CAUSE[s.cause]}</dd>
              </>
            ) : null}
            <dt>Last wake</dt>
            <dd>{s.lastWakeAt ? <ClockTime at={s.lastWakeAt} /> : "none yet"}</dd>
            <dt>Last refetch</dt>
            <dd>
              {active.length === 0 ? (
                "no active views"
              ) : (
                <ul>
                  {active
                    .filter((q) => q.state.dataUpdatedAt > 0)
                    .map((q) => (
                      <li key={q.queryHash}>
                        {q.queryKey.join(" / ")}: <ClockTime at={q.state.dataUpdatedAt} />
                      </li>
                    ))}
                </ul>
              )}
            </dd>
          </dl>
          <button type="button" className="btn" onClick={() => live.reconnectNow()}>
            Reconnect now
          </button>
        </div>
      ) : null}
    </div>
  );
}
