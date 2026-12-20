// The two passkey ceremonies of phone approval (ADR-0008 in ops-kit, flow step 6 and Decision 10). The page passes what
// the browser returns on unchanged, as base64url; it checks no signature (the machine does) and trusts nothing the
// server sent beyond using it as the prompt's input.
import {
  ApprovalAlgEdDSA,
  ApprovalAlgES256,
  ApprovalAlgRS256,
  type ApprovalAssertion,
  type Enrolment,
  type EnrolmentCompletion,
} from "../generated/cockpitapi";
import { enrolmentCode, fromBase64url, keyFingerprint, toBase64url } from "./bytes";

/** Why a ceremony did not finish. Each kind has one plain line on the screen; none sends anything. */
export type PasskeyFailure =
  | "unsupported" // no WebAuthn in this browser or page
  | "cancelled" // the person closed the prompt, it timed out, or no listed passkey is on this device (one error for all)
  | "no-public-key" // the browser gave no public key, or one with an algorithm the contract does not list
  | "bad-input" // the request or enrolment carried a value that is not base64url
  | "failed"; // anything else the browser reported

export class PasskeyError extends Error {
  readonly kind: PasskeyFailure;
  constructor(kind: PasskeyFailure, message: string) {
    super(message);
    this.name = "PasskeyError";
    this.kind = kind;
  }
}

function credentials(): CredentialsContainer {
  if (typeof navigator === "undefined" || !navigator.credentials || typeof PublicKeyCredential === "undefined") {
    throw new PasskeyError("unsupported", "This browser offers no passkeys here.");
  }
  return navigator.credentials;
}

function decoded(value: string, what: string): Uint8Array<ArrayBuffer> {
  const b = fromBase64url(value);
  if (!b || b.length === 0) throw new PasskeyError("bad-input", `The ${what} is not valid base64url.`);
  return b;
}

/**
 * Maps what the browser threw. A browser reports "the person cancelled", "the prompt timed out" and "none of the listed
 * passkeys is on this device" as the same NotAllowedError, on purpose (a page must not learn which passkeys a device
 * holds), so the three share one line.
 */
function fromBrowser(e: unknown): PasskeyError {
  if (e instanceof PasskeyError) return e;
  const name = e instanceof Error || (typeof e === "object" && e !== null && "name" in e) ? String((e as { name: unknown }).name) : "";
  if (name === "NotAllowedError" || name === "AbortError") {
    return new PasskeyError("cancelled", "The passkey prompt was closed or timed out, or none of this machine's passkeys is on this device. Nothing was sent.");
  }
  if (name === "SecurityError") return new PasskeyError("failed", "The browser refused the passkey prompt for this address (a passkey needs https on a DNS name, or localhost). Nothing was sent.");
  return new PasskeyError("failed", `The browser could not finish the passkey prompt${name ? ` (${name})` : ""}. Nothing was sent.`);
}

function assertionOf(cred: Credential | null): ApprovalAssertion {
  if (!cred || !(cred instanceof PublicKeyCredential) || !(cred.response instanceof AuthenticatorAssertionResponse)) {
    throw new PasskeyError("failed", "The browser returned no passkey answer. Nothing was sent.");
  }
  const r = cred.response;
  const out: ApprovalAssertion = {
    authenticator_data: toBase64url(r.authenticatorData),
    client_data_json: toBase64url(r.clientDataJSON),
    credential_id: toBase64url(cred.rawId),
    signature: toBase64url(r.signature),
  };
  if (r.userHandle && r.userHandle.byteLength > 0) out.user_handle = toBase64url(r.userHandle);
  return out;
}

/** The input of the approve prompt, exactly as the contract's fields give it. Exported for the tests. */
export function approveOptions(challenge: string, rpId: string, credentialIds: string[]): CredentialRequestOptions {
  return {
    publicKey: {
      challenge: decoded(challenge, "challenge"),
      rpId,
      allowCredentials: credentialIds.map((id) => ({ type: "public-key" as const, id: decoded(id, "credential id") })),
      userVerification: "required",
    },
  };
}

/** Step 6: the person's passkey signs the request's own challenge. The assertion is returned raw, as base64url. */
export async function approveWithPasskey(challenge: string, rpId: string, credentialIds: string[]): Promise<ApprovalAssertion> {
  const options = approveOptions(challenge, rpId, credentialIds);
  try {
    return assertionOf(await credentials().get(options));
  } catch (e) {
    throw fromBrowser(e);
  }
}

const ALGORITHMS = [ApprovalAlgES256, ApprovalAlgEdDSA, ApprovalAlgRS256];

export interface EnrolmentResult {
  completion: EnrolmentCompletion;
  /** Shown only after the server stored the completion; computed here from the key this page made. */
  code: string;
  fingerprint: string;
}

/** The input of the registration prompt. Exported for the tests. */
export function createOptions(e: Pick<Enrolment, "enrolment_id" | "machine_id" | "label" | "rp_id" | "reg_challenge">): CredentialCreationOptions {
  // The user handle is the enrolment's own id, so a second enrolment of one device (another machine, or a re-enrolment)
  // makes a second passkey instead of replacing the first.
  const userId = new Uint8Array(e.enrolment_id.match(/../g)?.map((h) => parseInt(h, 16)) ?? []);
  return {
    publicKey: {
      rp: { id: e.rp_id, name: "Cockpit phone approval" },
      user: { id: userId, name: `approvals for ${e.machine_id}`, displayName: `Approvals for ${e.label}` },
      challenge: decoded(e.reg_challenge, "registration challenge"),
      pubKeyCredParams: ALGORITHMS.map((alg) => ({ type: "public-key" as const, alg })),
      authenticatorSelection: { userVerification: "required", residentKey: "discouraged" },
      attestation: "none",
    },
  };
}

/** The new passkey, as the registration returned it: what the proof and the completion need. */
export interface Registered {
  rawId: ArrayBuffer;
  clientDataJSON: ArrayBuffer;
  spki: Uint8Array<ArrayBuffer>;
  alg: number;
  transports: string[];
}

type EnrolmentInput = Pick<Enrolment, "enrolment_id" | "machine_id" | "label" | "rp_id" | "reg_challenge" | "pop_challenge">;

/**
 * Decision 10, step 2, first half: the registration over the registration challenge. It refuses a key the machine could
 * not check (no public key from the browser, or an algorithm the contract does not list). Nothing is posted.
 */
export async function registerPasskey(e: EnrolmentInput): Promise<Registered> {
  const c = credentials();
  const options = createOptions(e);
  let created: Credential | null;
  try {
    created = await c.create(options);
  } catch (err) {
    throw fromBrowser(err);
  }
  if (!created || !(created instanceof PublicKeyCredential) || !(created.response instanceof AuthenticatorAttestationResponse)) {
    throw new PasskeyError("failed", "The browser returned no new passkey. Nothing was sent.");
  }
  const att = created.response;
  const spki = typeof att.getPublicKey === "function" ? att.getPublicKey() : null;
  const alg = typeof att.getPublicKeyAlgorithm === "function" ? att.getPublicKeyAlgorithm() : NaN;
  if (!spki || spki.byteLength === 0) throw new PasskeyError("no-public-key", "This browser did not give the new passkey's public key, so the machine could not check it. Nothing was sent.");
  if (!ALGORITHMS.includes(alg)) throw new PasskeyError("no-public-key", `The new passkey uses an algorithm (${String(alg)}) the machine does not accept. Nothing was sent.`);
  return {
    rawId: created.rawId,
    clientDataJSON: att.clientDataJSON,
    spki: new Uint8Array(spki),
    alg,
    transports: typeof att.getTransports === "function" ? att.getTransports() : [],
  };
}

/**
 * Decision 10, step 2, second half: an assertion with the new key over the proof challenge, then the completion body and
 * the code and fingerprint of that key. It is its own tap (a second gesture), because a browser may refuse a passkey
 * prompt that no tap started. Nothing is posted: the caller posts, and shows the code only once the server stored it.
 */
export async function provePasskey(e: EnrolmentInput, r: Registered): Promise<EnrolmentResult> {
  const c = credentials();
  const pop = decoded(e.pop_challenge, "proof challenge");
  const reg = decoded(e.reg_challenge, "registration challenge");
  let proof: ApprovalAssertion;
  try {
    proof = assertionOf(await c.get({ publicKey: { challenge: pop, rpId: e.rp_id, allowCredentials: [{ type: "public-key", id: r.rawId }], userVerification: "required" } }));
  } catch (err) {
    throw fromBrowser(err);
  }
  return {
    completion: {
      client_data_json: toBase64url(r.clientDataJSON),
      credential_id: toBase64url(r.rawId),
      proof,
      public_key_alg: r.alg,
      public_key_spki: toBase64url(r.spki),
      transports: r.transports,
    },
    code: await enrolmentCode(reg, r.spki),
    fingerprint: await keyFingerprint(r.spki),
  };
}
