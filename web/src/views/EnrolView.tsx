// The enrolment page, /approvals/enrol/<enrolment_id>: the link `opskit approvals enroll` prints at a machine's terminal
// (ADR-0008 in ops-kit, Decision 10). It registers a passkey for that machine, proves the new key with a second
// assertion, posts both, and only then shows the enrolment code and the key fingerprint, both computed here from the key
// this page made. The person types the code at the terminal and compares the fingerprint there. The page reads the
// enrolment once (no wake exists for one) and counts down by itself.
import { useEffect, useState, type ReactNode } from "react";
import { ApiError, NetworkError } from "../api/http";
import { fetchEnrolment, postCompletion } from "../api/approvals";
import { Glyph } from "../components/Icon";
import { LoadingState } from "../components/states";
import { EnrolmentCompleted, EnrolmentExpired, EnrolmentOpen, type Enrolment } from "../generated/cockpitapi";
import { enrolmentEnd } from "../approvals/model";
import { Countdown, useCountdown } from "../approvals/parts";
import { PasskeyError, provePasskey, registerPasskey, type EnrolmentResult, type Registered } from "../approvals/webauthn";

type Read = { kind: "loading" } | { kind: "unknown" } | { kind: "failed"; message: string } | { kind: "ok"; e: Enrolment };

type Step =
  | { kind: "start" }
  | { kind: "busy"; what: string }
  | { kind: "registered"; r: Registered }
  | { kind: "done"; result: EnrolmentResult }
  | { kind: "taken" } // another key completed this enrolment first (409, completed)
  | { kind: "unclear" } // 409, and the enrolment could not be read again
  | { kind: "expired"; madeKey: boolean };

const ENROLMENT_ID = /^[0-9a-f]{32}$/;

function Plain({ title, children }: { title: string; children: ReactNode }) {
  return (
    <section className="enrol">
      <h1 tabIndex={-1} data-route-heading>
        {title}
      </h1>
      {children}
    </section>
  );
}

function readFailure(e: unknown): string {
  if (e instanceof NetworkError) return "The server could not be reached.";
  if (e instanceof ApiError) return `The server answered ${e.status}${e.body?.error ? `: ${e.body.error}` : ""}.`;
  return "The enrolment could not be read.";
}

export function EnrolView({ id }: { id: string }) {
  const valid = ENROLMENT_ID.test(id);
  const [read, setRead] = useState<Read>(valid ? { kind: "loading" } : { kind: "unknown" });
  const [attempt, setAttempt] = useState(0);
  const [step, setStep] = useState<Step>({ kind: "start" });
  const [line, setLine] = useState<string | null>(null);

  // Read once (and again only when the person asks after a failure).
  useEffect(() => {
    if (!valid) return;
    const ac = new AbortController();
    fetchEnrolment(id, ac.signal).then(
      (e) => setRead({ kind: "ok", e }),
      (err: unknown) => {
        if (ac.signal.aborted) return;
        if (err instanceof ApiError && err.status === 404) setRead({ kind: "unknown" });
        else setRead({ kind: "failed", message: readFailure(err) });
      },
    );
    return () => ac.abort();
  }, [id, valid, attempt]);

  const e = read.kind === "ok" ? read.e : null;
  const left = useCountdown(e ? enrolmentEnd(e) : null);
  const timeUp = left !== null && left <= 0;

  if (read.kind === "loading") return <LoadingState what="the enrolment" />;
  if (read.kind === "unknown") {
    return (
      <Plain title="No such enrolment">
        <p>This server holds no enrolment for this link. Check the link the terminal printed, or start again at the terminal.</p>
      </Plain>
    );
  }
  if (read.kind === "failed") {
    return (
      <Plain title="Could not read the enrolment">
        <p role="alert">{read.message}</p>
        <button type="button" className="btn" onClick={() => { setRead({ kind: "loading" }); setAttempt((n) => n + 1); }}>
          Retry
        </button>
      </Plain>
    );
  }
  const en = read.e;
  const header = (
    <dl className="card__fields enrol__facts">
      <dt>Machine</dt>
      <dd dir="ltr" translate="no">
        {en.machine_id}
      </dd>
      <dt>Label</dt>
      <dd>
        <bdi>{en.label}</bdi>
      </dd>
    </dl>
  );

  if (step.kind === "done") {
    return (
      <Plain title="Passkey registered: finish at the terminal">
        {header}
        <p>The machine has not trusted this passkey yet. Finish at the terminal where you started:</p>
        <ol className="enrol__steps">
          <li>
            Type this enrolment code:
            <p className="approval__code enrol__code" dir="ltr" translate="no">
              {step.result.code}
            </p>
          </li>
          <li>
            The terminal then prints a key fingerprint. Compare it with this one, group by group:
            <p className="enrol__fingerprint" dir="ltr" translate="no">
              <code>{step.result.fingerprint}</code>
            </p>
          </li>
          <li>Type yes only if every group is the same. If anything differs, answer no.</li>
        </ol>
      </Plain>
    );
  }
  if (step.kind === "taken") {
    return (
      <Plain title="Another key was registered for this enrolment">
        {header}
        <p role="alert">
          Another key was registered for this enrolment before this page finished, so this page shows no code and no fingerprint. Answer no at the terminal, then start a
          new enrolment there.
        </p>
      </Plain>
    );
  }
  if (step.kind === "unclear") {
    return (
      <Plain title="Could not tell what happened">
        {header}
        <p role="alert">
          The server refused the completion and could not be read again, so this page cannot tell whether this passkey was stored. It shows no code and no fingerprint.
          Answer no at the terminal, then start a new enrolment there.
        </p>
      </Plain>
    );
  }
  if (en.state === EnrolmentCompleted) {
    return (
      <Plain title="This enrolment is already completed">
        {header}
        <p>A passkey was already registered for it. If that was not you, on this device, answer no at the terminal and start again there.</p>
      </Plain>
    );
  }
  if (en.state === EnrolmentExpired || step.kind === "expired" || timeUp) {
    // After step 1 this device holds a new passkey that no machine will ever trust; only the server stored nothing.
    const madeKey = step.kind === "registered" || (step.kind === "expired" && step.madeKey);
    return (
      <Plain title="This enrolment has expired">
        {header}
        <p>The server stored no passkey for this enrolment. Start a new enrolment at the terminal: opskit approvals enroll.</p>
        {madeKey ? <p>This device now holds the passkey created in step 1. No machine will use it: you can delete it in this device's passkey settings.</p> : null}
      </Plain>
    );
  }
  if (en.state !== EnrolmentOpen) {
    return (
      <Plain title="This enrolment cannot be used">
        <p>The server reports a state this page does not know. Start again at the terminal.</p>
      </Plain>
    );
  }

  const fail = (err: unknown) => {
    setLine(err instanceof PasskeyError ? err.message : "The passkey prompt did not finish. Nothing was sent.");
  };

  const register = async () => {
    setLine(null);
    setStep({ kind: "busy", what: "Waiting for the new passkey…" });
    try {
      setStep({ kind: "registered", r: await registerPasskey(en) });
    } catch (err) {
      setStep({ kind: "start" });
      fail(err);
    }
  };

  const prove = async (r: Registered) => {
    setLine(null);
    setStep({ kind: "busy", what: "Waiting for the passkey…" });
    let result: EnrolmentResult;
    try {
      result = await provePasskey(en, r);
    } catch (err) {
      setStep({ kind: "registered", r });
      fail(err);
      return;
    }
    try {
      await postCompletion(en.enrolment_id, result.completion);
      setStep({ kind: "done", result });
    } catch (err) {
      if (err instanceof ApiError && err.status === 409) {
        // Completed by someone else, or expired: read it again to say which. Never send again on our own.
        try {
          const now = await fetchEnrolment(en.enrolment_id);
          if (now.state === EnrolmentCompleted && now.completion?.public_key_spki === result.completion.public_key_spki) setStep({ kind: "done", result });
          else if (now.state === EnrolmentCompleted) setStep({ kind: "taken" });
          else setStep({ kind: "expired", madeKey: true });
        } catch {
          setStep({ kind: "unclear" });
        }
        return;
      }
      setStep({ kind: "registered", r });
      if (err instanceof ApiError && err.status === 401) setLine("Your session ended, so nothing was stored. Sign in again, then reload this page and start again.");
      else if (err instanceof NetworkError) setLine("The completion may not have reached the server. Reload this page to see what the server stores.");
      else setLine(`The server did not store the completion${err instanceof ApiError ? ` (${err.status})` : ""}.`);
    }
  };

  return (
    <section className="enrol">
      <h1 tabIndex={-1} data-route-heading>
        Enrol a passkey for phone approval
      </h1>
      {header}
      <Countdown left={left} ended="Expired" />
      <p>
        This registers a passkey on this device for approving this machine's requests. It takes two taps: one to create the passkey, one to confirm it. Then this page
        shows a code to type at the terminal and a fingerprint to compare there.
      </p>
      <p className="muted">Enrol only right after you checked the server you are using: a server taken over at this moment could register a key of its own.</p>
      <div className="approval__actions">
        {step.kind === "start" ? (
          <button type="button" className="btn btn--primary" onClick={() => void register()}>
            <Glyph name="lock" /> Step 1 of 2: create a passkey
          </button>
        ) : null}
        {step.kind === "registered" ? (
          <button type="button" className="btn btn--primary" onClick={() => void prove(step.r)}>
            <Glyph name="lock" /> Step 2 of 2: confirm the new passkey
          </button>
        ) : null}
        {step.kind === "busy" ? (
          <button type="button" className="btn btn--primary" disabled>
            {step.what}
          </button>
        ) : null}
      </div>
      {line ? (
        <p className="field__error" role="alert">
          <Glyph name="error" /> {line}
        </p>
      ) : null}
    </section>
  );
}
