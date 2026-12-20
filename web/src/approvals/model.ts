// Phone approval, the screen's rules as pure functions (ADR-0008 in ops-kit, "The flow that will be built", steps 5 to 7;
// the contract's approvals.go). Every field of a request is untrusted text from the server: these functions only read it.
import {
  ApprovalMaxTTLSeconds,
  ApprovalStateApplied,
  ApprovalStateApproved,
  ApprovalStateConsumed,
  ApprovalStateDenied,
  ApprovalStateExpired,
  ApprovalStatePending,
  ApprovalStateRejected,
  ApprovalUploaderAdmin,
  EnrolmentMaxTTLSeconds,
  type Approval,
  type ApprovalStatus,
  type Enrolment,
} from "../generated/cockpitapi";
import { parseTime } from "../lib/time";

/**
 * The two browser hints of contract 1.10 (ApprovalUpload.RPID and CredentialIDs): the machine's pinned RP ID and its
 * credential ids. The page passes them to the passkey prompt and checks nothing against them.
 */
export interface ApprovalHints {
  rp_id?: string;
  credential_ids?: string[] | null;
}
export type ApprovalWithHints = Approval & ApprovalHints;

/** The hints when the request carries usable ones; null for a request from a server that does not return them. */
export function hintsOf(a: ApprovalWithHints): { rpId: string; credentialIds: string[] } | null {
  const ids = Array.isArray(a.credential_ids) ? a.credential_ids.filter((x): x is string => typeof x === "string" && x !== "") : [];
  if (typeof a.rp_id !== "string" || a.rp_id === "" || ids.length === 0) return null;
  return { rpId: a.rp_id, credentialIds: ids };
}

/**
 * When the request stops being pending by the server's own rule: the earlier of its expires_at and its received_at plus
 * the contract's maximum lifetime. Null when neither time reads.
 */
export function lifeEnd(a: Pick<Approval, "expires_at" | "received_at">): number | null {
  return earlier(parseTime(a.expires_at), addSeconds(parseTime(a.received_at), ApprovalMaxTTLSeconds));
}

/** The same rule for an enrolment, with the enrolment's own maximum lifetime. */
export function enrolmentEnd(e: Pick<Enrolment, "expires_at" | "received_at">): number | null {
  return earlier(parseTime(e.expires_at), addSeconds(parseTime(e.received_at), EnrolmentMaxTTLSeconds));
}

const addSeconds = (t: number | null, s: number) => (t === null ? null : t + s * 1000);
function earlier(a: number | null, b: number | null): number | null {
  if (a === null) return b;
  if (b === null) return a;
  return Math.min(a, b);
}

/** "m:ss" for a count of milliseconds still to go (never negative; seconds rounded up, so 0:00 is the end). */
export function formatCountdown(ms: number): string {
  const s = Math.max(0, Math.ceil(ms / 1000));
  return `${Math.floor(s / 60)}:${String(s % 60).padStart(2, "0")}`;
}

/** How far the clocks may differ before the card says so. */
export const CLOCK_NOTE_MS = 30_000;

/**
 * A note about the server's and the machine's clocks, from the one pair of fields that compares them: created_at is the
 * machine's clock, received_at the server's, a moment later. A created_at more than 30 s after received_at can only be a
 * machine clock that is ahead. A received_at more than 30 s after created_at is a machine clock that is behind or an
 * upload that was late (the machine retries until expiry), and the fields cannot tell which.
 */
export function clockNote(a: Pick<Approval, "created_at" | "received_at">): string | null {
  const c = parseTime(a.created_at);
  const r = parseTime(a.received_at);
  if (c === null || r === null) return null;
  const d = c - r;
  if (d > CLOCK_NOTE_MS) return `The machine's clock reads about ${Math.round(d / 1000)} s ahead of the server's. The machine judges the expiry by its own clock.`;
  if (-d > CLOCK_NOTE_MS) return `The server received this ${Math.round(-d / 1000)} s after the machine made it: the machine's clock may be behind the server's, or the upload was late. The machine judges the expiry by its own clock.`;
  return null;
}

/** True for a request the admin token uploaded: no machine acts on it, so the screen offers no Approve. */
export const isAdminUpload = (a: Pick<Approval, "uploader">) => a.uploader === ApprovalUploaderAdmin;

/** Printable ASCII only, the contract's rule for a command text: a server that sends anything else is not to be approved on. */
export const printableAscii = (s: string) => s.length > 0 && /^[\x20-\x7e]+$/.test(s);

/** One machine status in words: "applied", "rejected (check V5)", with the machine's time. */
export function statusWords(s: Pick<ApprovalStatus, "state" | "check">): string {
  switch (s.state) {
    case ApprovalStateApplied:
      return "applied: the machine checked the passkey answer and wrote a single-use token";
    case ApprovalStateConsumed:
      return "consumed: the agent's retry used the token";
    case ApprovalStateExpired:
      return "expired at the machine";
    case ApprovalStateRejected:
      return s.check === "V1"
        ? "rejected by the machine (check V1): the request had expired at the machine, or the machine has no such request"
        : `rejected by the machine (check ${s.check || "not named"})`;
    case ApprovalStateDenied:
      return "refused at the machine's terminal";
    default:
      return `reported "${s.state}"`;
  }
}

/** True when the refusal was made at the machine (opskit approvals deny), not by a person on this screen. */
export function deniedAtMachine(a: Pick<Approval, "state" | "machine_status">): boolean {
  const ms = a.machine_status ?? [];
  return a.state === ApprovalStateDenied && ms.length > 0 && ms[ms.length - 1]!.state === ApprovalStateDenied;
}

/** The decision in a few words, for a request that left pending. */
export function decisionWords(a: Pick<Approval, "state" | "machine_status" | "assertion">): string {
  switch (a.state) {
    case ApprovalStatePending:
      return "waiting for a person";
    case ApprovalStateApproved:
      return "approved with a passkey; waiting for the machine to check it";
    case ApprovalStateApplied:
      return "approved; the machine checked it and wrote its token";
    case ApprovalStateConsumed:
      return "approved; the agent used it";
    case ApprovalStateRejected:
      return "approved, then rejected by the machine";
    case ApprovalStateDenied:
      return deniedAtMachine(a) ? "refused at the machine's terminal" : "refused by a person";
    case ApprovalStateExpired:
      return a.assertion ? "approved, then expired at the machine before use" : "expired before anyone answered";
    default:
      return `state "${a.state}"`;
  }
}

/** What the card says after this page sent an approval, by the state the server now reports. */
export function sentLine(a: Pick<Approval, "state" | "machine_id" | "machine_status">): string {
  const last = (a.machine_status ?? []).at(-1);
  switch (a.state) {
    case ApprovalStateApproved:
      return `Sent; waiting for ${a.machine_id} to check it.`;
    case ApprovalStateApplied:
    case ApprovalStateConsumed:
    case ApprovalStateRejected:
    case ApprovalStateExpired:
      return last ? `${a.machine_id} reported: ${statusWords(last)}.` : `The request is ${a.state}.`;
    default:
      return `The request is ${a.state}.`;
  }
}
