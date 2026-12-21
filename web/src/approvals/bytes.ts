// Bytes for phone approval: base64url as the contract writes it, and the two values the enrolment page shows, computed
// in the page from what the browser returned, never taken from the server (ADR-0008 in ops-kit, Decision 10).

const ALPHABET = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_";
const INDEX = new Map([...ALPHABET].map((c, i) => [c, i]));

/** Unpadded base64url (RFC 4648 section 5), the encoding of every byte field of the contract. */
export function toBase64url(bytes: ArrayBuffer | Uint8Array): string {
  const b = bytes instanceof Uint8Array ? bytes : new Uint8Array(bytes);
  let out = "";
  for (let i = 0; i < b.length; i += 3) {
    const n = (b[i]! << 16) | ((b[i + 1] ?? 0) << 8) | (b[i + 2] ?? 0);
    out += ALPHABET[(n >> 18) & 63]! + ALPHABET[(n >> 12) & 63]!;
    if (i + 1 < b.length) out += ALPHABET[(n >> 6) & 63]!;
    if (i + 2 < b.length) out += ALPHABET[n & 63]!;
  }
  return out;
}

/**
 * Decodes unpadded base64url with zero padding bits, the contract's one spelling of a byte string; anything else (padding,
 * another alphabet, a length no encoding has, non-zero padding bits) is null.
 */
export function fromBase64url(s: string): Uint8Array<ArrayBuffer> | null {
  if (s.length % 4 === 1) return null;
  const out = new Uint8Array(Math.floor((s.length * 3) / 4));
  let acc = 0;
  let bits = 0;
  let o = 0;
  for (const c of s) {
    const v = INDEX.get(c);
    if (v === undefined) return null;
    acc = (acc << 6) | v;
    bits += 6;
    if (bits >= 8) {
      bits -= 8;
      out[o++] = (acc >> bits) & 0xff;
    }
  }
  if ((acc & ((1 << bits) - 1)) !== 0) return null; // padding bits must be zero
  return out;
}

export function toHex(bytes: Uint8Array): string {
  return Array.from(bytes, (b) => b.toString(16).padStart(2, "0")).join("");
}

/** LP(x): a 4-byte big-endian length, then x (ADR-0008, Decision 2). */
export function lengthPrefixed(...parts: Uint8Array[]): Uint8Array<ArrayBuffer> {
  const out = new Uint8Array(parts.reduce((n, p) => n + 4 + p.length, 0));
  const view = new DataView(out.buffer);
  let at = 0;
  for (const p of parts) {
    view.setUint32(at, p.length, false);
    out.set(p, at + 4);
    at += 4 + p.length;
  }
  return out;
}

async function sha256(data: Uint8Array<ArrayBuffer>): Promise<Uint8Array> {
  return new Uint8Array(await crypto.subtle.digest("SHA-256", data));
}

export const ENROL_CODE_DOMAIN = "opskit-approval-enrol-code/v1";

/**
 * The enrolment code the person types at the terminal: lower-case hex of the first 4 bytes of
 * SHA-256(LP(domain) ‖ LP(registration challenge, 32 raw bytes) ‖ LP(public key, SPKI DER)). It binds the key, so the
 * page can show it only for a key it made.
 */
export async function enrolmentCode(regChallenge: Uint8Array, spki: Uint8Array): Promise<string> {
  const d = await sha256(lengthPrefixed(new TextEncoder().encode(ENROL_CODE_DOMAIN), regChallenge, spki));
  return toHex(d.subarray(0, 4));
}

/** The key fingerprint the person compares with the terminal's: SHA-256 of the SPKI DER, lower-case hex, groups of 4. */
export async function keyFingerprint(spki: Uint8Array<ArrayBuffer>): Promise<string> {
  return toHex(await sha256(spki)).replace(/(.{4})(?=.)/g, "$1 ");
}
