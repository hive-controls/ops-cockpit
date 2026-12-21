// Approvals (ADR-0008 in ops-kit, "The flow that will be built", steps 5 and 6), phone first. A machine whose policy
// floor blocked a command asks here; a person reads the whole command, compares the approval code with the code the
// terminal printed, and approves with a passkey or refuses. The server only carries the answer: the machine checks it.
// Every field is untrusted text from the server and is rendered as text only.
import { useEffect, useId, useMemo, useRef, useState, type FormEvent } from "react";
import { useQueryClient } from "@tanstack/react-query";
import { ApiError, NetworkError } from "../api/http";
import { postApprove, postDeny, rereadApproval, useApproval, useDecidedApprovals, usePendingApprovals } from "../api/approvals";
import { useNodes } from "../api/nodes";
import { Chip } from "../components/Chip";
import { DataState } from "../components/DataState";
import { Glyph } from "../components/Icon";
import { useAnnounce } from "../components/LiveRegion";
import { EmptyState, ErrorState } from "../components/states";
import { DateTime } from "../components/Time";
import { ApprovalMaxReasonBytes, ApprovalStateDenied, ApprovalStateExpired, ApprovalStatePending, type Approval, type ApprovalAssertion, type Node } from "../generated/cockpitapi";
import { bodyText } from "../lib/text";
import { parseTime } from "../lib/time";
import {
  clockNote,
  decisionWords,
  hintsOf,
  isAdminUpload,
  lifeEnd,
  printableAscii,
  sentLine,
  statusWords,
} from "../approvals/model";
import { useScreenGate } from "../approvals/gate";
import { CommandBox, CommandLength, Countdown, LastSeen, useCountdown } from "../approvals/parts";
import { NotificationsPanel } from "../push/NotificationsPanel";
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

function Facts({ a }: { a: Approval }) {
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

function Rules({ a }: { a: Approval }) {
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

function MachineLine({ a, nodes }: { a: Approval; nodes: Node[] | undefined }) {
  return (
    <div className="approval__machine">
      <span className="approval__machine-id" dir="ltr" translate="no">
        {a.machine_id}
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

/**
 * One request in "Waiting for you" (flow step 5). While `live` (the server lists it as pending) it has Approve and Refuse,
 * gated by the screen (approvals/gate.ts). Once it is no longer live without an answer from this page (answered
 * elsewhere, expired, gone), it stays where it is, without buttons, saying what the server now stores.
 */
function RequestCard({ a, live, nodes, onSent }: { a: Approval; live: boolean; nodes: Node[] | undefined; onSent: (id: string, s: Sent) => void }) {
  const qc = useQueryClient();
  const announce = useAnnounce();
  const headId = useId();
  const cmdId = useId();
  const reasonId = useId();
  const endRef = useRef<HTMLSpanElement>(null);
  const boxRef = useRef<HTMLDivElement>(null);
  const controlsRef = useRef<HTMLDivElement>(null);
  const formRef = useRef<HTMLDivElement>(null);
  const gate = useScreenGate({ end: endRef, box: boxRef, controls: controlsRef, form: formRef }, live);
  // What the ceremony checks once it returns: the card still shows this request, and the request is still waiting.
  const now = useRef({ id: a.request_id, live });
  useEffect(() => {
    now.current = { id: a.request_id, live };
    return () => {
      now.current = { id: "", live: false };
    };
  });
  const end = lifeEnd(a);
  // No wake arrives for an expiry by time: the shell reads every approvals list again a second after the earliest end.
  const left = useCountdown(live ? end : null);
  const expired = left !== null && left <= 0;
  const stored = useApproval(a.request_id, !live);
  const [busy, setBusy] = useState<"approve" | "deny" | null>(null);
  const [line, setLine] = useState<string | null>(null);
  const [refusing, setRefusing] = useState(false);
  const [reason, setReason] = useState("");
  // An assertion whose post failed on the way (network): the server may hold it, so a finished card can say so.
  const [lost, setLost] = useState<ApprovalAssertion | null>(null);
  const admin = isAdminUpload(a);
  const hints = hintsOf(a);
  const ascii = printableAscii(a.command_text);
  const note = clockNote(a);
  const reasonBytes = new TextEncoder().encode(reason).length;

  const approve = async () => {
    // Everything that reaches the prompt and the post is this card's own request, as it was at the tap.
    const req = a;
    const h = hintsOf(req);
    if (!h) return;
    setBusy("approve");
    setLine(null);
    let assertion: ApprovalAssertion;
    try {
      assertion = await approveWithPasskey(req.challenge, h.rpId, h.credentialIds);
    } catch (e) {
      setLine(e instanceof PasskeyError ? e.message : "The passkey prompt did not finish. Nothing was sent.");
      setBusy(null);
      return;
    }
    if (now.current.id !== req.request_id || !now.current.live) {
      setLine("This request stopped waiting while the passkey prompt was open. Nothing was sent.");
      setBusy(null);
      return;
    }
    try {
      await postApprove(req.request_id, assertion);
      announce(`Sent; waiting for ${req.machine_id} to check it`);
      onSent(req.request_id, { kind: "approve", assertion, conflict: false });
    } catch (e) {
      if (e instanceof ApiError && e.status === 409) onSent(req.request_id, { kind: "approve", assertion, conflict: true });
      else {
        if (e instanceof NetworkError) setLost(assertion);
        setLine(postFailure(e));
      }
    } finally {
      setBusy(null);
      void rereadApproval(qc, req.request_id);
    }
  };

  const deny = async (ev: FormEvent) => {
    ev.preventDefault();
    if (reasonBytes > ApprovalMaxReasonBytes || !gate.formSettled) return;
    const id = a.request_id;
    setBusy("deny");
    setLine(null);
    try {
      await postDeny(id, reason);
      announce("Refused");
      onSent(id, { kind: "deny", conflict: false });
    } catch (e) {
      if (e instanceof ApiError && e.status === 409) onSent(id, { kind: "deny", conflict: true });
      else setLine(postFailure(e));
    } finally {
      setBusy(null);
      void rereadApproval(qc, id);
    }
  };

  let blocked: string | null = null;
  if (admin) blocked = "No machine acts on an admin upload, so it cannot be approved. You can refuse it.";
  else if (!hints) blocked = "This request carries no passkey ids, so it cannot be approved here. You can refuse it.";
  else if (expired) blocked = "This request has expired. The machine can ask again.";
  else if (!ascii) blocked = "This command holds characters outside printable ASCII. No machine sends such a request: do not approve it.";
  else if (!gate.fits) blocked = "The page is wider than the screen, so part of the command may be hidden. Approve is off until the whole command fits.";
  else if (!gate.endSeen) blocked = "Read the whole command first: Approve is enabled once its end has been on screen.";

  let finished: string | null = null;
  if (!live) {
    const s = stored.data;
    if (stored.error instanceof ApiError && stored.error.status === 404) finished = "This request is no longer on the server.";
    else if (!s) finished = stored.isError ? "No longer waiting. Could not read what the server stores." : "No longer waiting. Reading what the server stores…";
    else if (s.state === ApprovalStatePending) finished = "The server no longer lists this request as waiting.";
    else if (s.state === ApprovalStateExpired) finished = "No longer waiting: it expired before anyone answered.";
    else if (lost && s.assertion?.credential_id === lost.credential_id) finished = "No longer waiting: approved with this passkey, perhaps by your tap whose answer was lost.";
    else finished = `No longer waiting: ${decisionWords(s)}.`;
  }

  return (
    <article className={live ? "card approval" : "card approval approval--finished"} aria-labelledby={headId}>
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
        <CommandBox text={a.command_text} endRef={endRef} boxRef={boxRef} labelledBy={cmdId} />
        <CommandLength text={a.command_text} />
      </div>
      <div className="approval__code-block">
        <p className="approval__label">Approval code</p>
        <p className="approval__code" dir="ltr" translate="no">
          {a.approval_code}
        </p>
        <p className="muted">Compare it with the code the terminal printed. If they differ, refuse.</p>
      </div>
      {finished !== null ? (
        <p className="approval__sent" role="status">
          {finished}
        </p>
      ) : (
        <>
          <Countdown left={left} ended="Expired" />
          {note ? (
            <p className="muted approval__note">
              <Glyph name="warn" /> {note}
            </p>
          ) : null}
          {/* data-gate: the gate's values, for a test that waits on them to say why when it fails. */}
          <div
            className="approval__actions"
            ref={controlsRef}
            data-gate={`endSeen=${gate.endSeen} fits=${gate.fits} settled=${gate.settled} formSettled=${gate.formSettled}`}
          >
            {admin || !hints ? null : (
              <button
                type="button"
                className="btn btn--primary"
                disabled={blocked !== null || !gate.settled || busy !== null}
                aria-describedby={blocked ? `${headId}-why` : undefined}
                onClick={() => void approve()}
              >
                <Glyph name="lock" />
                {busy === "approve" ? "Waiting for the passkey…" : "Approve with passkey"}
              </button>
            )}
            {refusing ? null : (
              <button type="button" className="btn btn--danger" disabled={!gate.settled} onClick={() => setRefusing(true)}>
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
              <div className="approval__actions" ref={formRef}>
                <button type="submit" className="btn btn--danger" disabled={busy === "deny" || reasonBytes > ApprovalMaxReasonBytes || !gate.formSettled}>
                  {busy === "deny" ? "Refusing…" : "Refuse this request"}
                </button>
                <button type="button" className="btn" disabled={busy === "deny"} onClick={() => setRefusing(false)}>
                  Keep it
                </button>
              </div>
            </form>
          ) : null}
        </>
      )}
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
  else if (a.state === ApprovalStateExpired) line = "It expired before your answer arrived.";
  else if (a.state === ApprovalStateDenied) line = mine && !sent.conflict ? "Refused." : `Already answered: ${decisionWords(a)}.`;
  else if (sent.kind === "approve" && mine) line = sentLine(a);
  else if (sent.kind === "approve" && a.assertion && a.assertion.credential_id === sent.assertion?.credential_id) line = "Already approved with this passkey, perhaps by your earlier tap.";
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

function Statuses({ a }: { a: Approval }) {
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
function DecidedItem({ a }: { a: Approval }) {
  return (
    <li className="card approval approval--decided">
      <div className="approval__machine">
        <span className="approval__machine-id" dir="ltr" translate="no">
          {a.machine_id}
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

/**
 * The cards of "Waiting for you", in the order they were first shown: oldest first, a new request added at the end. A card
 * never leaves or moves by itself; "Clear finished" (or leaving the view) removes the cards that no longer wait.
 */
interface Shown {
  order: string[];
  last: Map<string, Approval>; // the latest copy the pending list gave of each shown request
  cleared: Set<string>; // ids the person cleared: never shown again in this view
}

const receivedAt = (a: Approval) => parseTime(a.received_at) ?? 0;
const oldestFirst = (x: Approval, y: Approval) => receivedAt(x) - receivedAt(y) || (x.request_id < y.request_id ? -1 : x.request_id > y.request_id ? 1 : 0);

function withArrivals(s: Shown, list: Approval[]): Shown {
  const known = new Set(s.order);
  const fresh = list.filter((a) => !known.has(a.request_id) && !s.cleared.has(a.request_id)).sort(oldestFirst);
  const last = new Map(s.last);
  for (const a of list) if (known.has(a.request_id) || fresh.includes(a)) last.set(a.request_id, a);
  return { order: [...s.order, ...fresh.map((a) => a.request_id)], last, cleared: s.cleared };
}

export function ApprovalsView({ fleetOffered }: { fleetOffered: boolean }) {
  const pending = usePendingApprovals(true);
  const decided = useDecidedApprovals(true);
  const nodes = useNodes(fleetOffered).data;
  const [sent, setSent] = useState<Map<string, Sent>>(new Map());
  const [shown, setShown] = useState<Shown>({ order: [], last: new Map(), cleared: new Set() });
  const [from, setFrom] = useState<Approval[] | undefined>(undefined);
  if (pending.data !== from) {
    // Adjusting state to a new list while rendering (not in an effect), so the new cards are there in the same paint.
    setFrom(pending.data);
    setShown((s) => withArrivals(s, pending.data ?? []));
  }
  const onSent = (id: string, s: Sent) => setSent((m) => new Map(m).set(id, s));
  const live = new Map((pending.data ?? []).map((a) => [a.request_id, a]));
  // The requests still waiting, from a list that loaded cleanly: the panel closes every other approval notification.
  const pendingData = pending.status === "success" ? pending.data : undefined;
  const waiting = useMemo(() => (pendingData ? new Set(pendingData.map((a) => a.request_id)) : undefined), [pendingData]);
  const isFinished = (id: string) => sent.has(id) || !live.has(id);
  const finishedCount = shown.order.filter(isFinished).length;
  const clearFinished = () => {
    const gone = shown.order.filter(isFinished);
    setShown((s) => {
      const last = new Map(s.last);
      for (const id of gone) last.delete(id);
      return { order: s.order.filter((id) => !gone.includes(id)), last, cleared: new Set([...s.cleared, ...gone]) };
    });
    setSent((m) => {
      const n = new Map(m);
      for (const id of gone) n.delete(id);
      return n;
    });
  };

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
      <section aria-labelledby="approvals-pending">
        <div className="approvals__head">
          <h2 id="approvals-pending">Waiting for you</h2>
          <button type="button" className="btn" disabled={finishedCount === 0} onClick={clearFinished}>
            Clear finished
          </button>
        </div>
        {pending.data === undefined ? (
          <DataState query={pending} what="pending requests">
            {() => null}
          </DataState>
        ) : (
          <>
            {shown.order.length === 0 ? (
              <EmptyState title="No request is waiting.">A request appears here when a machine asks.</EmptyState>
            ) : (
              <div className="approvals__list">
                {shown.order.map((id) => {
                  const s = sent.get(id);
                  if (s) return <SentCard key={id} id={id} sent={s} nodes={nodes} />;
                  const a = live.get(id) ?? shown.last.get(id);
                  return a ? <RequestCard key={id} a={a} live={live.has(id)} nodes={nodes} onSent={onSent} /> : null;
                })}
              </div>
            )}
            {/* Below the cards, never above them: a line that appears must not move a card's buttons. */}
            {pending.status === "error" ? <ErrorState inline what="pending requests" error={pending.error} lastLoadedAt={pending.dataUpdatedAt || undefined} onRetry={() => void pending.refetch()} /> : null}
          </>
        )}
      </section>
      {/* Below the waiting cards, never above them: the panel's lines change and must not move a card's buttons. */}
      <NotificationsPanel waiting={waiting} />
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
