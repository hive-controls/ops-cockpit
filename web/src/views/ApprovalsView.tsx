// Approvals (ADR-0008 in ops-kit, "The flow that will be built", steps 5 and 6), phone first. A machine whose policy
// floor blocked a command asks here; a person reads the whole command, compares the approval code with the code the
// terminal printed, and approves with a passkey or refuses. The server only carries the answer: the machine checks it.
// Every field is untrusted text from the server and is rendered as text only.
import { useId, useRef, useState, type FormEvent } from "react";
import { useQueryClient } from "@tanstack/react-query";
import { ApiError, NetworkError } from "../api/http";
import { postApprove, postDeny, REREAD_AFTER_END_MS, rereadApproval, useApproval, useDecidedApprovals, usePendingApprovals } from "../api/approvals";
import { useNodes } from "../api/nodes";
import { Chip } from "../components/Chip";
import { DataState } from "../components/DataState";
import { Glyph } from "../components/Icon";
import { useAnnounce } from "../components/LiveRegion";
import { EmptyState } from "../components/states";
import { DateTime } from "../components/Time";
import { ApprovalMaxReasonBytes, ApprovalStateDenied, ApprovalStatePending, type ApprovalAssertion, type Node } from "../generated/cockpitapi";
import { bodyText } from "../lib/text";
import {
  clockNote,
  decisionWords,
  hintsOf,
  isAdminUpload,
  lifeEnd,
  printableAscii,
  sentLine,
  statusWords,
  type ApprovalWithHints,
} from "../approvals/model";
import { CommandBox, CommandLength, Countdown, LastSeen, useCountdown, useSeenOnce } from "../approvals/parts";
import { approveWithPasskey, PasskeyError } from "../approvals/webauthn";

/** What this page sent for a request, so its card stays on screen and can say whose answer the server kept. */
interface Sent {
  kind: "approve" | "deny";
  assertion?: ApprovalAssertion;
  conflict: boolean; // the server answered 409: another answer was there first
}

const sameAssertion = (a: ApprovalAssertion | undefined, b: ApprovalAssertion | undefined) =>
  !!a &&
  !!b &&
  a.credential_id === b.credential_id &&
  a.authenticator_data === b.authenticator_data &&
  a.client_data_json === b.client_data_json &&
  a.signature === b.signature;

/** The line for a failed post. A post is never sent again by the page: the person decides whether to tap again. */
function postFailure(e: unknown): string {
  if (e instanceof ApiError && e.status === 401) return "Your session ended, so nothing was stored. Sign in again, then tap again.";
  if (e instanceof ApiError && e.status === 403) return "The server refused the answer (403): it accepts answers only from a signed-in browser at its own address.";
  if (e instanceof NetworkError) return "The answer may not have reached the server. The card shows what the server stores once it answers again.";
  if (e instanceof ApiError) return `The server did not store the answer (${e.status}${e.body?.error ? `: ${e.body.error}` : ""}).`;
  return "The answer was not stored.";
}

function Facts({ a }: { a: ApprovalWithHints }) {
  return (
    <dl className="card__fields">
      <dt>Repository</dt>
      <dd>
        <bdi>{a.repo_name}</bdi>
      </dd>
      <dt>Folder</dt>
      <dd>{a.folder ? <bdi>{a.folder}</bdi> : <span className="muted">the repository's own folder</span>}</dd>
      <dt>Harness</dt>
      <dd>
        <bdi>{a.harness}</bdi>
      </dd>
      <dt>Session</dt>
      <dd>
        <bdi>{a.session_hint}</bdi>
      </dd>
    </dl>
  );
}

function Rules({ a }: { a: ApprovalWithHints }) {
  const rules = Array.isArray(a.rules) ? a.rules : [];
  return (
    <div>
      <p className="approval__label">What the floor blocked</p>
      <ul className="approval__rules">
        {rules.map((r, i) => (
          // The rules of one stored request, in the order sent.
          <li key={i}>
            <bdi>{r.words}</bdi> <span className="muted">({r.rule_id})</span>
          </li>
        ))}
      </ul>
    </div>
  );
}

function MachineLine({ a, nodes }: { a: ApprovalWithHints; nodes: Node[] | undefined }) {
  return (
    <div className="approval__machine">
      <span className="approval__machine-id">
        <bdi>{a.machine_id}</bdi>
      </span>
      {isAdminUpload(a) ? (
        <Chip tone="inert" glyph="warn">
          admin upload: not from an enrolled machine
        </Chip>
      ) : null}
      <LastSeen machineId={a.machine_id} nodes={nodes} />
    </div>
  );
}

/** One pending request (flow step 5). */
function PendingCard({ a, nodes, onSent }: { a: ApprovalWithHints; nodes: Node[] | undefined; onSent: (id: string, s: Sent) => void }) {
  const qc = useQueryClient();
  const announce = useAnnounce();
  const headId = useId();
  const cmdId = useId();
  const reasonId = useId();
  const endRef = useRef<HTMLSpanElement>(null);
  const seenEnd = useSeenOnce(endRef);
  const end = lifeEnd(a);
  // No wake arrives for an expiry by time: when the count ends, the page reads the request again.
  const left = useCountdown(end, () => setTimeout(() => void rereadApproval(qc, a.request_id), REREAD_AFTER_END_MS));
  const expired = left !== null && left <= 0;
  const [busy, setBusy] = useState<"approve" | "deny" | null>(null);
  const [line, setLine] = useState<string | null>(null);
  const [refusing, setRefusing] = useState(false);
  const [reason, setReason] = useState("");
  const admin = isAdminUpload(a);
  const hints = hintsOf(a);
  const ascii = printableAscii(a.command_text);
  const note = clockNote(a);
  const reasonBytes = new TextEncoder().encode(reason).length;

  const approve = async () => {
    if (!hints) return;
    setBusy("approve");
    setLine(null);
    let assertion: ApprovalAssertion;
    try {
      assertion = await approveWithPasskey(a.challenge, hints.rpId, hints.credentialIds);
    } catch (e) {
      setLine(e instanceof PasskeyError ? e.message : "The passkey prompt did not finish. Nothing was sent.");
      setBusy(null);
      return;
    }
    try {
      await postApprove(a.request_id, assertion);
      announce(`Sent; waiting for ${a.machine_id} to check it`);
      onSent(a.request_id, { kind: "approve", assertion, conflict: false });
    } catch (e) {
      if (e instanceof ApiError && e.status === 409) onSent(a.request_id, { kind: "approve", assertion, conflict: true });
      else setLine(postFailure(e));
    } finally {
      setBusy(null);
      void rereadApproval(qc, a.request_id);
    }
  };

  const deny = async (ev: FormEvent) => {
    ev.preventDefault();
    if (reasonBytes > ApprovalMaxReasonBytes) return;
    setBusy("deny");
    setLine(null);
    try {
      await postDeny(a.request_id, reason);
      announce("Refused");
      onSent(a.request_id, { kind: "deny", conflict: false });
    } catch (e) {
      if (e instanceof ApiError && e.status === 409) onSent(a.request_id, { kind: "deny", conflict: true });
      else setLine(postFailure(e));
    } finally {
      setBusy(null);
      void rereadApproval(qc, a.request_id);
    }
  };

  let blocked: string | null = null;
  if (admin) blocked = "No machine acts on an admin upload, so it cannot be approved. You can refuse it.";
  else if (expired) blocked = "This request has expired. The machine can ask again.";
  else if (!ascii) blocked = "This command holds characters outside printable ASCII. No machine sends such a request: do not approve it.";
  else if (!hints) blocked = "This server did not send which passkeys the machine holds, so it cannot be approved here. Use the terminal: opskit override.";
  else if (!seenEnd) blocked = "Read the whole command first: Approve is enabled once its end has been on screen.";

  return (
    <article className="card approval" aria-labelledby={headId}>
      <h3 id={headId} className="visually-hidden">
        Request from {a.machine_id}
      </h3>
      <MachineLine a={a} nodes={nodes} />
      <Facts a={a} />
      <Rules a={a} />
      <div>
        <p className="approval__label" id={cmdId}>
          The whole command
        </p>
        <CommandBox text={a.command_text} endRef={endRef} labelledBy={cmdId} />
        <CommandLength text={a.command_text} />
      </div>
      <div className="approval__code-block">
        <p className="approval__label">Approval code</p>
        <p className="approval__code">
          <bdi>{a.approval_code}</bdi>
        </p>
        <p className="muted">Compare it with the code the terminal printed. If they differ, refuse.</p>
      </div>
      <Countdown left={left} ended="Expired" />
      {note ? (
        <p className="muted approval__note">
          <Glyph name="warn" /> {note}
        </p>
      ) : null}
      <div className="approval__actions">
        {admin ? null : (
          <button type="button" className="btn btn--primary" disabled={blocked !== null || busy !== null} aria-describedby={blocked ? `${headId}-why` : undefined} onClick={() => void approve()}>
            <Glyph name="lock" />
            {busy === "approve" ? "Waiting for the passkey…" : "Approve with passkey"}
          </button>
        )}
        {refusing ? null : (
          <button type="button" className="btn btn--danger" onClick={() => setRefusing(true)}>
            Refuse
          </button>
        )}
      </div>
      {blocked ? (
        <p id={`${headId}-why`} className="muted">
          {blocked}
        </p>
      ) : null}
      {refusing ? (
        <form className="approval__refuse" onSubmit={(ev) => void deny(ev)}>
          <div className="field">
            <label htmlFor={reasonId}>Reason (optional)</label>
            <textarea id={reasonId} rows={2} value={reason} onChange={(e) => setReason(e.target.value)} aria-describedby={`${reasonId}-size`} />
            <span id={`${reasonId}-size`} className={reasonBytes > ApprovalMaxReasonBytes ? "field__error" : "muted"}>
              {reasonBytes} of {ApprovalMaxReasonBytes} bytes
            </span>
          </div>
          <div className="approval__actions">
            <button type="submit" className="btn btn--danger" disabled={busy === "deny" || reasonBytes > ApprovalMaxReasonBytes}>
              {busy === "deny" ? "Refusing…" : "Refuse this request"}
            </button>
            <button type="button" className="btn" disabled={busy === "deny"} onClick={() => setRefusing(false)}>
              Keep it
            </button>
          </div>
        </form>
      ) : null}
      {line ? (
        <p className="field__error" role="alert">
          <Glyph name="error" /> {line}
        </p>
      ) : null}
    </article>
  );
}

/** A request this page answered: what the server now stores, and later what the machine reported (flow steps 6 and 7). */
function SentCard({ id, sent, nodes }: { id: string; sent: Sent; nodes: Node[] | undefined }) {
  const q = useApproval(id, true);
  const a = q.data;
  if (!a) return <article className="card approval">{q.isError ? <p className="field__error">Could not read request {id} again.</p> : <p className="muted">Reading the stored answer…</p>}</article>;
  const mine = sent.kind === "approve" ? sameAssertion(a.assertion, sent.assertion) : a.state === ApprovalStateDenied && !a.assertion;
  let line: string;
  if (a.state === ApprovalStatePending) line = "The server still reads this request as waiting.";
  else if (a.state === ApprovalStateDenied) line = mine && !sent.conflict ? "Refused." : `Already answered: ${decisionWords(a)}.`;
  else if (sent.kind === "approve" && mine) line = sentLine(a);
  else line = `Already answered before yours: ${decisionWords(a)}.`;
  return (
    <article className="card approval approval--sent">
      <MachineLine a={a} nodes={nodes} />
      <CommandBox text={a.command_text} />
      <p className="approval__sent" role="status">
        {line}
      </p>
      <Statuses a={a} />
    </article>
  );
}

function Statuses({ a }: { a: ApprovalWithHints }) {
  const ms = Array.isArray(a.machine_status) ? a.machine_status : [];
  if (ms.length === 0) return null;
  return (
    <ul className="approval__statuses">
      {ms.map((s, i) => (
        // The machine's reports, in the order the server received them.
        <li key={i}>
          {statusWords(s)} <span className="muted">(machine time <bdi>{s.at}</bdi>)</span>
        </li>
      ))}
    </ul>
  );
}

/** One request that left pending (flow step 7), plain. */
function DecidedItem({ a }: { a: ApprovalWithHints }) {
  return (
    <li className="card approval approval--decided">
      <div className="approval__machine">
        <span className="approval__machine-id">
          <bdi>{a.machine_id}</bdi>
        </span>
        {isAdminUpload(a) ? <span className="muted">admin upload: not from an enrolled machine</span> : null}
      </div>
      <CommandBox text={a.command_text} />
      <p>
        <strong>{decisionWords(a)}</strong>
        {a.decided_at ? (
          <>
            {" "}
            <span className="muted">
              at <DateTime iso={a.decided_at} />
            </span>
          </>
        ) : null}
      </p>
      {a.reason ? (
        <p>
          Reason: <bdi className="approval__reason">{bodyText(a.reason)}</bdi>
        </p>
      ) : null}
      <Statuses a={a} />
    </li>
  );
}

export function ApprovalsView({ fleetOffered }: { fleetOffered: boolean }) {
  const pending = usePendingApprovals(true);
  const decided = useDecidedApprovals(true);
  const nodes = useNodes(fleetOffered).data;
  const [sent, setSent] = useState<Map<string, Sent>>(new Map());
  const onSent = (id: string, s: Sent) => setSent((m) => new Map(m).set(id, s));

  return (
    <section className="approvals">
      <div className="view__head">
        <h1 tabIndex={-1} data-route-heading>
          Approvals
        </h1>
      </div>
      <p className="approvals__intro">
        A machine asks here when its policy floor blocked a command that you allowed to be approved by phone. Read the whole command, compare the approval code with the code
        the terminal printed, then approve with your passkey or refuse. The machine checks every answer itself. The Cockpit cannot approve anything by itself, but you must
        trust it to show you the true command.
      </p>
      {sent.size > 0 ? (
        <section aria-labelledby="approvals-sent">
          <h2 id="approvals-sent">Your answers</h2>
          <div className="approvals__list">
            {[...sent].map(([id, s]) => (
              <SentCard key={id} id={id} sent={s} nodes={nodes} />
            ))}
          </div>
        </section>
      ) : null}
      <section aria-labelledby="approvals-pending">
        <h2 id="approvals-pending">Waiting for you</h2>
        <DataState
          query={pending}
          what="pending requests"
          isEmpty={(d) => d.filter((a) => !sent.has(a.request_id)).length === 0}
          empty={<EmptyState title="No request is waiting.">A request appears here when a machine asks.</EmptyState>}
        >
          {(list) => (
            <div className="approvals__list">
              {list
                .filter((a) => !sent.has(a.request_id))
                .map((a) => (
                  <PendingCard key={a.request_id} a={a} nodes={nodes} onSent={onSent} />
                ))}
            </div>
          )}
        </DataState>
      </section>
      <section aria-labelledby="approvals-decided">
        <h2 id="approvals-decided">Decided</h2>
        <DataState query={decided} what="decided requests" isEmpty={(d) => d.length === 0} empty={<EmptyState title="Nothing decided yet.">Answered and expired requests are listed here.</EmptyState>}>
          {(list) => (
            <ul className="approvals__list plain-list">
              {list.map((a) => (
                <DecidedItem key={a.request_id} a={a} />
              ))}
            </ul>
          )}
        </DataState>
      </section>
    </section>
  );
}
