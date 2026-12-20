// The shared states of UI spec 1.4. Views use these through DataState and the
// route guards; none invents its own copy for loading, empty, error, stale,
// disconnected, not-offered or not-signed-in.
import { useEffect, useState, type ReactNode } from "react";
import { ApiError, NetworkError } from "../api/http";
import { Glyph } from "./Icon";
import { ClockTime } from "./Time";

/** True once `ms` have passed since mount. */
export function useAfter(ms: number): boolean {
  const [past, setPast] = useState(false);
  useEffect(() => {
    const h = setTimeout(() => setPast(true), ms);
    return () => clearTimeout(h);
  }, [ms]);
  return past;
}

export const SKELETON_DELAY_MS = 150;
export const STILL_LOADING_MS = 10_000;

/** Skeleton after 150 ms, "Still loading…" with Retry after 10 s. */
export function LoadingState({ what, onRetry }: { what: string; onRetry?: () => void }) {
  const showSkeleton = useAfter(SKELETON_DELAY_MS);
  const slow = useAfter(STILL_LOADING_MS);
  return (
    <div className="state state--loading" role="status" aria-busy="true">
      <span className="visually-hidden">Loading {what}</span>
      {showSkeleton ? (
        <div className="skeleton" aria-hidden="true">
          <span className="skeleton__bar" />
          <span className="skeleton__bar skeleton__bar--short" />
          <span className="skeleton__bar" />
        </div>
      ) : null}
      {slow ? (
        <p>
          Still loading {what}…{" "}
          {onRetry ? (
            <button type="button" className="btn" onClick={onRetry}>
              Retry
            </button>
          ) : null}
        </p>
      ) : null}
    </div>
  );
}

export function describeFailure(error: unknown): { request: string | undefined; status: string; hint: string | undefined; serverMessage: string | undefined } {
  if (error instanceof ApiError) {
    return { request: error.request, status: String(error.status), hint: error.body?.hint, serverMessage: error.body?.error };
  }
  if (error instanceof NetworkError) {
    return { request: error.request, status: "network error", hint: undefined, serverMessage: undefined };
  }
  return { request: undefined, status: "unexpected error", hint: undefined, serverMessage: error instanceof Error ? error.message : undefined };
}

/**
 * H7: failure copy names what failed, the request, the status and the last-good
 * time. `{error, hint}` from the server is shown verbatim in the details.
 */
export function ErrorState({
  what,
  error,
  lastLoadedAt,
  onRetry,
  inline = false,
}: {
  what: string;
  error: unknown;
  lastLoadedAt: number | undefined;
  onRetry: () => void;
  inline?: boolean;
}) {
  const f = describeFailure(error);
  return (
    <div className={`state state--error${inline ? " state--inline" : ""}`} role="alert">
      <p className="state__title">
        <Glyph name="error" /> Could not load {what}
        {f.request ? ` (${f.request} → ${f.status})` : ` (${f.status})`}.{" "}
        {lastLoadedAt ? (
          <>
            Last loaded <ClockTime at={lastLoadedAt} />.
          </>
        ) : (
          "Nothing has loaded yet."
        )}
      </p>
      <p className="state__actions">
        <button type="button" className="btn" onClick={onRetry}>
          Retry
        </button>
      </p>
      <details className="state__details">
        <summary>Details</summary>
        <dl>
          <dt>Request</dt>
          <dd>{f.request ?? "unknown"}</dd>
          <dt>Status</dt>
          <dd>{f.status}</dd>
          {f.serverMessage ? (
            <>
              <dt>Server said</dt>
              <dd>{f.serverMessage}</dd>
            </>
          ) : null}
          {f.hint ? (
            <>
              <dt>Hint</dt>
              <dd>{f.hint}</dd>
            </>
          ) : null}
        </dl>
      </details>
    </div>
  );
}

/** 403: the session is valid but too low. Names the verb and the missing tier only. */
export function ForbiddenState({ verb, tier = "read" }: { verb: string; tier?: string }) {
  return (
    <div className="state state--error" role="alert">
      <p className="state__title">
        <Glyph name="lock" /> Your session cannot {verb}.
      </p>
      <p>This needs the {tier} tier.</p>
    </div>
  );
}

/**
 * 429 (and a 503 that names Retry-After): honours the wait with a countdown and
 * holds Retry until it ends. Nothing here retries by itself.
 */
export function RateLimitedState({ retryAfterSec, onRetry, title = "Too many requests." }: { retryAfterSec: number | undefined; onRetry: () => void; title?: string }) {
  const [left, setLeft] = useState(retryAfterSec ?? 0);
  useEffect(() => {
    if (!retryAfterSec) return;
    const h = setInterval(() => setLeft((n) => Math.max(0, n - 1)), 1000);
    return () => clearInterval(h);
  }, [retryAfterSec]);
  return (
    <div className="state state--error" role="alert">
      <p className="state__title">
        <Glyph name="paused" /> {title}{" "}
        {retryAfterSec ? (left > 0 ? `You can try again in ${left} s.` : "You can try again now.") : "Try again shortly."}
      </p>
      <p>
        <button type="button" className="btn" onClick={onRetry} disabled={left > 0}>
          Retry
        </button>
      </p>
    </div>
  );
}

/** A capability the server does not advertise. */
export function NotOfferedState({ what }: { what: string }) {
  return (
    <section className="state state--notoffered" aria-labelledby="not-offered-title">
      <h1 id="not-offered-title" tabIndex={-1} data-route-heading>
        {what}
      </h1>
      <p role="status">
        <Glyph name="info" /> Not offered by this server.
      </p>
      <p>This server does not advertise the capability this view needs, so nothing is shown here.</p>
    </section>
  );
}

/** Shown in place of a view while the session is gone; the gate itself is SessionGate. */
export function UnauthenticatedState() {
  return (
    <div className="state" role="status">
      <p>
        <Glyph name="lock" /> Signing in again… Your place and anything you typed are kept.
      </p>
    </div>
  );
}

/** First-run empty state for a complete, unfiltered list: what populates it and the exact command. */
export function EmptyState({ title, children }: { title: string; children: ReactNode }) {
  return (
    <div className="state state--empty">
      <p className="state__title">{title}</p>
      {children}
    </div>
  );
}

/** Old data, not lost contact: a notice that previous results are being shown. */
export function RefreshingMark() {
  return (
    // No role: a second live region on every refetch would be noise. aria-busy on the wrapper carries the state.
    <span className="refreshing">
      <Glyph name="refresh" /> Refreshing…
    </span>
  );
}
