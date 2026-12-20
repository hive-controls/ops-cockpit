// A stand-in for navigator.credentials in component tests (jsdom has no WebAuthn). It records the options each call got
// and answers with fixed bytes, or throws what the test asks for. It proves what the page passes and posts, not that a
// browser signs: the real ceremony is proven in Chromium with its virtual authenticator (e2e/approvals.spec.ts).
import { vi } from "vitest";

class FakePublicKeyCredential {
  constructor(
    public rawId: ArrayBuffer,
    public response: unknown,
  ) {}
}
class FakeAssertionResponse {
  constructor(
    public authenticatorData: ArrayBuffer,
    public clientDataJSON: ArrayBuffer,
    public signature: ArrayBuffer,
    public userHandle: ArrayBuffer | null,
  ) {}
}
class FakeAttestationResponse {
  constructor(
    public clientDataJSON: ArrayBuffer,
    private spki: ArrayBuffer | null,
    private alg: number,
  ) {}
  getPublicKey() {
    return this.spki;
  }
  getPublicKeyAlgorithm() {
    return this.alg;
  }
  getTransports() {
    return ["internal"];
  }
}

const bytes = (...b: number[]) => new Uint8Array(b).buffer;

export interface FakeWebauthn {
  get: ReturnType<typeof vi.fn>;
  create: ReturnType<typeof vi.fn>;
  /** The next get rejects with a DOMException of this name. */
  failNextGet(name: string): void;
  /** The next create gives this public key (null: none) and algorithm. */
  nextKey(spki: ArrayBuffer | null, alg: number): void;
}

export function installFakeWebauthn(): FakeWebauthn {
  let failGet: string | null = null;
  let key: { spki: ArrayBuffer | null; alg: number } = { spki: bytes(0x30, 0x59, 1, 2, 3), alg: -7 };
  const get = vi.fn(async () => {
    if (failGet) {
      const n = failGet;
      failGet = null;
      throw new DOMException("refused", n);
    }
    return new FakePublicKeyCredential(bytes(9, 9, 9), new FakeAssertionResponse(bytes(1, 2, 3), bytes(4, 5, 6), bytes(7, 8), null));
  });
  const create = vi.fn(async () => new FakePublicKeyCredential(bytes(9, 9, 9), new FakeAttestationResponse(bytes(11, 12), key.spki, key.alg)));
  vi.stubGlobal("PublicKeyCredential", FakePublicKeyCredential);
  vi.stubGlobal("AuthenticatorAssertionResponse", FakeAssertionResponse);
  vi.stubGlobal("AuthenticatorAttestationResponse", FakeAttestationResponse);
  Object.defineProperty(navigator, "credentials", { configurable: true, value: { get, create } });
  return {
    get,
    create,
    failNextGet: (n) => {
      failGet = n;
    },
    nextKey: (spki, alg) => {
      key = { spki, alg };
    },
  };
}

/** IntersectionObserver for jsdom: an element counts as on screen once the test says so. */
export function installFakeIntersection() {
  const observers: { cb: IntersectionObserverCallback; els: Element[] }[] = [];
  class FakeIO {
    constructor(private cb: IntersectionObserverCallback) {
      observers.push({ cb, els: [] });
    }
    observe(el: Element) {
      observers.find((o) => o.cb === this.cb)!.els.push(el);
    }
    disconnect() {}
    unobserve() {}
    takeRecords() {
      return [];
    }
  }
  vi.stubGlobal("IntersectionObserver", FakeIO);
  return {
    /** Every observed element is now on screen. */
    showAll() {
      for (const o of observers) o.cb(o.els.map((target) => ({ target, isIntersecting: true }) as unknown as IntersectionObserverEntry), {} as IntersectionObserver);
    },
  };
}
