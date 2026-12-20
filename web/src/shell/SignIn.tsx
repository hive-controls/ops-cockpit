import { useEffect, useRef, useState } from "react";
import { useQueryClient } from "@tanstack/react-query";
import { ApiError, NetworkError } from "../api/http";
import { clearExpired } from "../api/authGate";
import { fetchMeta, isFullMeta, metaKey } from "../api/meta";
import { signIn } from "../api/session";
import { Glyph } from "../components/Icon";

const ERR_ID = "signin-error";

interface Failure {
  message: string;
  /** Seconds until another attempt is allowed (429). */
  waitSec?: number;
}

export const NOT_CONFIGURED =
  "Sign-in is not set up on this server. The operator sets OPS_COCKPIT_LOGIN_SECRET (or --login-secret-file) and restarts the server; the README's “Sign-in and machine tokens” section describes it.";

/** What the server's answer to POST /v1/session means for the person at the form. */
export function failureFor(e: unknown): Failure {
  if (e instanceof NetworkError) return { message: "Could not reach the server. Check your connection and try again." };
  if (e instanceof ApiError) {
    switch (e.status) {
      case 401:
        return { message: "The login secret was not accepted." };
      case 429:
        return { message: "Too many sign-in attempts.", waitSec: e.retryAfterSec ?? 30 };
      case 503:
        // The server's database is busy: nothing is wrong with the secret.
        return { message: "The server is busy. Nothing was lost; try again.", waitSec: e.retryAfterSec };
      case 501:
        return { message: NOT_CONFIGURED };
      case 403:
        return {
          message:
            "Sign-in was refused because this page's address does not match the server's configured address. Open Cockpit at its configured address.",
        };
      case 400:
        return { message: "The server could not read the sign-in request. Reload the page and try again." };
      default:
        return { message: `Sign-in failed (${e.request} → ${e.status}).` };
    }
  }
  return { message: "Sign-in failed unexpectedly." };
}

/** What the server's answer to DELETE /v1/session means. The session is still open. */
export function signOutFailureFor(e: unknown): string {
  if (e instanceof NetworkError) return "Could not reach the server, so you are still signed in. Try again.";
  if (e instanceof ApiError) {
    if (e.status === 503) return "The server is busy, so you are still signed in. Try again.";
    if (e.status === 403)
      return "Sign-out was refused because this page's address does not match the server's configured address, so you are still signed in.";
    return `Sign-out failed (${e.request} → ${e.status}); you are still signed in.`;
  }
  return "Sign-out failed unexpectedly; you are still signed in.";
}

export const SESSION_NOT_KEPT =
  "Your browser did not keep the session — this server must be served over HTTPS.";

/**
 * The login-secret form (ADR-0007 D7.3). The secret is read from an
 * uncontrolled password field, the field is cleared at once, and the value
 * exists only as the argument of signIn(): it is never in React state, a URL,
 * storage, a log or the query cache. The form is method="post" so that even
 * without script the secret could never travel in a URL.
 */
export function SignInForm({ inPlace = false }: { inPlace?: boolean }) {
  const qc = useQueryClient();
  const input = useRef<HTMLInputElement>(null);
  const [failure, setFailure] = useState<Failure | null>(null);
  const [wait, setWait] = useState(0);
  const [busy, setBusy] = useState(false);

  useEffect(() => {
    if (wait <= 0) return;
    const h = setInterval(() => setWait((n) => Math.max(0, n - 1)), 1000);
    return () => clearInterval(h);
  }, [wait]);

  // Focus the field after a failure (and on first show), so the error is read from where the user is.
  useEffect(() => {
    input.current?.focus();
  }, [failure]);

  async function submit(e: React.FormEvent<HTMLFormElement>) {
    e.preventDefault();
    const el = input.current;
    if (!el || busy || wait > 0) return;
    const secret = el.value;
    el.value = ""; // cleared immediately
    if (!secret) {
      setFailure({ message: "Enter the login secret." });
      return;
    }
    setBusy(true);
    setFailure(null);
    try {
      await signIn(secret);
    } catch (err) {
      const f = failureFor(err);
      setFailure(f);
      setWait(f.waitSec ?? 0);
      setBusy(false);
      return;
    }
    try {
      const meta = await fetchMeta();
      if (!isFullMeta(meta)) {
        setFailure({ message: SESSION_NOT_KEPT });
        setBusy(false);
        return;
      }
      qc.setQueryData(metaKey, meta);
    } catch {
      setFailure({ message: "Signed in, but the server's answer could not be read. Reload the page." });
      setBusy(false);
      return;
    }
    clearExpired();
    // Every failed GET is retried once; nothing state-changing is replayed.
    void qc.invalidateQueries();
    setBusy(false);
  }

  const described = failure ? ERR_ID : undefined;
  return (
    <form method="post" className="signin" onSubmit={(e) => void submit(e)} noValidate>
      <div className="field">
        <label htmlFor="login-secret">Login secret</label>
        <input
          ref={input}
          id="login-secret"
          name="login_secret"
          type="password"
          autoComplete="current-password"
          autoCapitalize="off"
          spellCheck={false}
          aria-invalid={failure ? true : undefined}
          aria-describedby={described}
          disabled={busy}
        />
      </div>
      {failure ? (
        <p id={ERR_ID} className="field__error" role="alert">
          <Glyph name="error" /> {failure.message}
          {wait > 0 ? ` Try again in ${wait} s.` : failure.waitSec ? " You can try again now." : ""}
        </p>
      ) : null}
      <button type="submit" className="btn btn--primary" disabled={busy || wait > 0}>
        {busy ? "Signing in…" : inPlace ? "Sign in again" : "Continue"}
      </button>
    </form>
  );
}
