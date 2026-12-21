import { describe, expect, it } from "vitest";
import { enrolmentCode, fromBase64url, keyFingerprint, lengthPrefixed, toBase64url } from "./bytes";

// The enrolment code and key fingerprint vectors. MACHINE are the machine side's (ops-kit, internal/approvals); WEB were
// computed outside this code base from the same definition, with throw-away test keys. Both must hold, so the page and
// the terminal print the same eight characters and the same fingerprint for one key.
const MACHINE = [
  { alg: "ES256", reg: "000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f",
    spki: "3059301306072a8648ce3d020106082a8648ce3d03010703420004515c3d6eb9e396b904d3feca7f54fdcd0cc1e997bf375dca515ad0a6c3b4035f4536be3a50f318fbf9a5475902a221502bef0d57e08c53b2cc0a56f17d9f9354",
    code: "6202b371", fingerprint: "f1d5 9449 b727 165d e732 bf28 3338 122b 9962 8a61 5918 fedc 67d8 78ff fcf4 7da7" },
  { alg: "EdDSA", reg: "a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5",
    spki: "302a300506032b65700321002543b92ff1095511476adc8369db6ddc933665a11978dda1404ee1066ca9559d",
    code: "ecdc3314", fingerprint: "788d e509 6f8b 530e ef97 a401 5cff b7cf eb26 0c23 795b 846b f811 2682 a93b 1101" },
  { alg: "RS256", reg: "c7f5394dd62ce6b7370aee9ca7995ad7178315bdad008370a6fad71ea6b4efc3",
    spki: "30820122300d06092a864886f70d01010105000382010f003082010a0282010100cbb39283f89a3b3b5c36ea7bccf280ef1d055415e0c542181516063ecd1fb84dbb5a8e3857346c59306f8e6277a4dac51103bd3487a521cf79bc2bddc05368c395c92b4d2ab409857dbad0f8cbabd34597a6634db2bfe2d3478b17b543c90c1c6e237b5324eb6cb28950671510f1e03a6b5fd28063f01f74073c692e4d5cfa99bdb795ace9a96d5d1e0ab7278b9b17f7abb6ab5c86289db6144d19dc8558af43cc01bceed8b6fd64e1a9ceaa2ab3c0b858fb9d219d291c6d0d4ef605389ce2e40ccfcd22a27274d83601b51da40e8cc476157bbf2d2e30ac9921d6c0653fca5f7f844993fbf935cb4884ace0cc9c10498656b605b001c518eea3cce78549c5610203010001",
    code: "85582f80", fingerprint: "20b7 3c5b 368d ed2b 5742 2898 0506 eb40 5631 5357 5b6b 67ae 1539 6900 d1d4 88f8" },
];
const WEB = [
  { alg: "ES256", reg: "ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff",
    spki: "3059301306072a8648ce3d020106082a8648ce3d03010703420004088699de6ede724c7b4bc136a0677011df5a81b2103b8ed0751c86224b44a0d3139acf4fd45efa87ef833d8fd3a112f7e7eb78f0ef2a28d94ab6a4fc2121aa5a",
    code: "6348b9d3", fingerprint: "e751 5335 f445 189b c3bc 5e5d ec00 0675 df90 773f ac26 b6da 7056 7d5e 06e5 bd14" },
  { alg: "EdDSA", reg: "1f1e1d1c1b1a191817161514131211100f0e0d0c0b0a09080706050403020100",
    spki: "302a300506032b65700321005666f2429c7391f4f017d6d05bbb8184a50182cc382b6c7306108d885d5c264b",
    code: "9c528919", fingerprint: "49cb 574f aa40 4cf0 b740 d21a f366 81b7 be90 3b0e 2807 3a10 c050 2ee6 62ad ac79" },
  { alg: "RS256", reg: "45db9558a6b697ea1f3868c30c2cb2c8c5c098b7a9af261790b59017fac5bd98",
    spki: "30820122300d06092a864886f70d01010105000382010f003082010a02820101009688be6d8073fdd2280907d8d8587cbe9044a99ad807491779bd558e65bea03598f26712203bd78f979af4ec710138977e90afb814ec42914a25b60f5024059b65f313e6bc008aed49d2f8d3487d248e5832ce6fcd2b7b7369ac8d7648f2e941ef2d3854673bc787d422e05c2a0aa406addd558b59f4d3a35d57034f0952aecd6d705ac1439256ac4cfaa3192c1a66c5aa612246b36350a538e32baf0c753a50418f7b3bd00c73f10225df7469b5a19af9ab8519ecd2dc9676f3e11f02a70c5b303e9a480fa485278faf4b9e7bd31f5197362bb1baff5618009bbdf21c739afe4bd21d8d5ccc981c2dbc16426347532726b0ee5b881cc141b2469699b343db770203010001",
    code: "dbc66222", fingerprint: "386d faa3 be71 9aa7 dc88 e462 c04d a7d7 e8d0 6656 5509 70b3 a6ef e4ca 502c 6cb4" },
];
const hex = (h: string) => new Uint8Array(h.match(/../g)!.map((b) => parseInt(b, 16)));

describe("enrolment code and key fingerprint", () => {
  for (const v of [...MACHINE, ...WEB]) {
    it(`${v.alg}: code ${v.code}`, async () => {
      expect(await enrolmentCode(hex(v.reg), hex(v.spki))).toBe(v.code);
      expect(await keyFingerprint(hex(v.spki))).toBe(v.fingerprint);
    });
  }

  it("the code binds the key: another key with the same challenge gives another code", async () => {
    const [a, b] = [MACHINE[0]!, MACHINE[1]!];
    expect(await enrolmentCode(hex(a.reg), hex(b.spki))).not.toBe(a.code);
  });

  it("the fingerprint is 16 groups of 4 lower-case hex digits with one space between groups", async () => {
    expect(await keyFingerprint(hex(WEB[0]!.spki))).toMatch(/^[0-9a-f]{4}( [0-9a-f]{4}){15}$/);
  });
});

describe("base64url", () => {
  it("round-trips every length", () => {
    for (let n = 0; n < 40; n++) {
      const b = new Uint8Array(n).map((_, i) => (i * 37 + n) & 0xff);
      const s = toBase64url(b);
      expect(s).toMatch(/^[A-Za-z0-9_-]*$/);
      expect(Array.from(fromBase64url(s)!)).toEqual(Array.from(b));
    }
  });

  it("is the contract's one spelling: padding, other alphabets, impossible lengths and non-zero padding bits are refused", () => {
    expect(fromBase64url("AA==")).toBeNull();
    expect(fromBase64url("A+/")).toBeNull();
    expect(fromBase64url("AAAAA")).toBeNull();
    expect(fromBase64url("AB")).toBeNull(); // "A" "B" leaves non-zero padding bits; "AA" is the one spelling of 0x00
    expect(Array.from(fromBase64url("AA")!)).toEqual([0]);
  });

  it("matches a known value", () => {
    expect(toBase64url(new Uint8Array([0xfb, 0xff, 0xbf]))).toBe("-_-_");
    expect(toBase64url(new TextEncoder().encode("hello"))).toBe("aGVsbG8");
  });
});

describe("LP", () => {
  it("is a 4-byte big-endian length then the bytes", () => {
    expect(Array.from(lengthPrefixed(new Uint8Array([7, 8]), new Uint8Array([])))).toEqual([0, 0, 0, 2, 7, 8, 0, 0, 0, 0]);
  });
});
