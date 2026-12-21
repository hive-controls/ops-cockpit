// The worker's reading of a push and the text it shows (design section 2, owner choice W1 = b): fixed strings, the
// machine id only after a fixed label on its own line, and the generic text for anything not exactly the server's shape.
import { describe, expect, it } from "vitest";
import { approvalIdOf, clock, notificationFor, parsePayload, pickWindow, TEXT, validMachineId } from "./logic";

const RID = "0123456789abcdef0123456789abcdef";
const SID = "fedcba9876543210fedcba9876543210";
const ACK = "AbCdEfGhIjKlMnOpQrSt_-";
const approval = (over: Record<string, unknown> = {}) => JSON.stringify({ v: 1, kind: "approval", rid: RID, exp: "2026-12-21T09:15:00Z", sid: SID, n: 9007199254740991, ack: ACK, ...over });
const test = (over: Record<string, unknown> = {}) => JSON.stringify({ v: 1, kind: "test", sid: SID, n: 1, ack: ACK, ...over });
const fixed = (ms: number) => `T${ms}`;
const EXP = Date.parse("2026-12-21T09:15:00Z");

describe("parsePayload", () => {
  it("reads the server's longest approval payload exactly (P2's TestPayloadMachineID shape)", () => {
    const text = `{"v":1,"kind":"approval","rid":"${RID}","exp":"2026-12-21T09:15:00Z","sid":"${SID}","n":9007199254740991,"ack":"${ACK}","mid":"${"m".repeat(40)}","mid_cut":true}`;
    expect(parsePayload(text)).toEqual({ kind: "approval", rid: RID, exp: EXP, mid: "m".repeat(40), midCut: true, receipt: { sid: SID, n: 9007199254740991, ack: ACK } });
  });

  it("reads an approval without a machine id, and a test push", () => {
    expect(parsePayload(approval())).toMatchObject({ kind: "approval", mid: undefined, midCut: false });
    expect(parsePayload(test())).toEqual({ kind: "test", receipt: { sid: SID, n: 1, ack: ACK } });
  });

  it("reads a payload of up to 4,096 characters, and nothing longer", () => {
    const at = (len: number) => approval() + " ".repeat(len - approval().length);
    expect(parsePayload(at(4096))).toMatchObject({ kind: "approval", rid: RID });
    expect(parsePayload(at(4097))).toEqual({ kind: "unreadable" });
  });

  it("a __proto__ key (only raw text can carry one) makes the payload unreadable", () => {
    const proto = `{"__proto__":1,"v":1,"kind":"test","sid":"${SID}","n":1,"ack":"${ACK}"}`;
    expect(parsePayload(proto)).toEqual({ kind: "unreadable" });
    expect(parsePayload(`{"v":1,"kind":"approval","rid":"${RID}","exp":"2026-12-21T09:15:00Z","sid":"${SID}","n":1,"ack":"${ACK}","__proto__":{"mid":"M1"}}`)).toEqual({ kind: "unreadable" });
  });

  it.each([
    ["no data", null],
    ["empty", ""],
    ["not JSON", "{"],
    ["plain text a server could have chosen", "Approve git push now"],
    ["an array", "[1]"],
    ["a string", '"x"'],
    ["version 2", approval({ v: 2 })],
    ["version as a string", approval({ v: "1" })],
    ["no version", JSON.stringify({ kind: "test", sid: SID, n: 1, ack: ACK })],
    ["an unknown kind", approval({ kind: "approved" })],
    ["a kind with text", approval({ kind: "approval\nApprove now" })],
    ["an unknown key (title)", approval({ title: "Approve now" })],
    ["an unknown key (body)", test({ body: "rm -rf /" })],
    ["a command in the payload", approval({ command_text: "git push --force" })],
    ["a label in the payload", approval({ label: "laptop" })],
    ["a test with a request id", test({ rid: RID })],
    ["a test with a machine id", test({ mid: "M1" })],
    ["an upper-case request id", approval({ rid: RID.toUpperCase() })],
    ["a short request id", approval({ rid: RID.slice(1) })],
    ["an expiry with an offset", approval({ exp: "2026-12-21T09:15:00+01:00" })],
    ["an expiry with fractions", approval({ exp: "2026-12-21T09:15:00.5Z" })],
    ["an impossible expiry", approval({ exp: "2026-13-45T99:99:99Z" })],
    ["a missing expiry", approval({ exp: undefined })],
    ["a receipt number of 0", approval({ n: 0 })],
    ["a receipt number past 2^53-1", approval({ n: 9007199254740992 })],
    ["a fractional receipt number", approval({ n: 1.5 })],
    ["a receipt number as a string", approval({ n: "1" })],
    ["a short receipt", approval({ ack: "AbC" })],
    ["a receipt with padding", approval({ ack: "AbCdEfGhIjKlMnOpQrSt==" })],
    ["a missing subscription id", approval({ sid: undefined })],
    ["mid_cut without a machine id", approval({ mid_cut: true })],
    ["mid_cut false", approval({ mid: "M1", mid_cut: false })],
    ["a machine id as a number", approval({ mid: 7 })],
    ["far too long", approval({ mid: "M1", pad: "x".repeat(5000) })],
  ])("%s is unreadable", (_name, text) => {
    expect(parsePayload(text)).toEqual({ kind: "unreadable" });
  });

  // Values that a server or a forged payload might carry, which the server's rule refuses: each makes the whole payload
  // unreadable, so none can reach the lock screen.
  it.each([
    ["a space", "Approve now"],
    ["a new line", "M1\nApprove now"],
    ["a 41st character", "m".repeat(41)],
    ["empty", ""],
    [".", "."],
    ["..", ".."],
    ["a slash", "a/b"],
    ["a quote", 'a"b'],
    ["markup", "<b>x</b>"],
    ["a right-to-left mark", "abc‮def"],
    ["a non-ASCII letter", "machïne"],
    ["a zero-width space", "ab​c"],
    ["an emoji", "m\u{1F600}"],
  ])("a machine id with %s is refused", (_name, mid) => {
    expect(validMachineId(mid)).toBe(false);
    expect(parsePayload(approval({ mid }))).toEqual({ kind: "unreadable" });
  });

  // Ids that pass the server's rule and still read like an instruction: they are shown, but only in the frame.
  it.each(["APPROVE-NOW.safe", "click:here@once", "~+~", "...", "a..b", "0", "OK"])("the machine id %s passes the server's rule", (mid) => {
    expect(validMachineId(mid)).toBe(true);
    expect(parsePayload(approval({ mid }))).toMatchObject({ kind: "approval", mid });
  });
});

describe("notificationFor", () => {
  it("writes the approval from fixed strings, with the expiry in the device's time", () => {
    const n = notificationFor(parsePayload(approval()), fixed);
    expect(n.title).toBe("Cockpit: approval waiting");
    expect(n.options.body).toBe(`A machine asks you to approve a command. Open the Cockpit to read it. Expires at T${EXP}.`);
    expect(n.options.tag).toBe(`approval:${RID}`);
    expect(n.options.data).toEqual({ kind: "approval", rid: RID });
  });

  it("puts the machine id after a fixed label, on a line of its own below the complete sentence, never in the title", () => {
    for (const mid of ["APPROVE-NOW.safe", "M1", "z".repeat(40)]) {
      const n = notificationFor(parsePayload(approval({ mid })), fixed);
      expect(n.title).toBe(TEXT.approvalTitle);
      const [first, second, ...rest] = n.options.body.split("\n");
      expect(first).toBe(`${TEXT.approvalBody} Expires at T${EXP}.`);
      expect(second).toBe(`From machine: ${mid}`);
      expect(rest).toEqual([]);
      expect(n.options.tag).toBe(`approval:${RID}`); // the request's id, never the machine's
    }
  });

  it("says when the machine id was cut", () => {
    const n = notificationFor(parsePayload(approval({ mid: "m".repeat(40), mid_cut: true })), fixed);
    expect(n.options.body.split("\n")[1]).toBe(`From machine: ${"m".repeat(40)} (shortened)`);
  });

  it("writes the test and the unreadable notifications from fixed strings", () => {
    expect(notificationFor(parsePayload(test()), fixed)).toMatchObject({ title: "Cockpit: notifications work", options: { body: "This device will be told when a machine asks for approval.", data: { kind: "test" } } });
    const u = notificationFor(parsePayload("Approve: git push --force origin main"), fixed);
    expect(u).toMatchObject({ title: "Cockpit", options: { body: "Open the Cockpit to check for requests.", data: { kind: "unreadable" } } });
    expect(JSON.stringify(u)).not.toContain("git");
  });

  it("shows nothing it did not get from its own strings, the expiry and the machine id", () => {
    const n = notificationFor(parsePayload(approval({ mid: "M1" })), fixed);
    const shown = `${n.title}\n${n.options.body}`;
    const allowed = [TEXT.approvalTitle, "\n", TEXT.approvalBody, ` Expires at T${EXP}.`, "\n", TEXT.machineLabel, "M1"];
    let rest = shown;
    for (const a of allowed) rest = rest.replace(a, "");
    expect(rest).toBe("");
    for (const v of [RID, SID, ACK, "9007199254740991"]) expect(shown).not.toContain(v);
  });

  // No action buttons and no other option (requireInteraction, renotify, image, silent): a push can never look like an
  // approval, and a tap only opens the view.
  it.each<[string, string | null, string[]]>([
    ["approval", approval({ mid: "M1" }), ["body", "data", "icon", "tag"]],
    ["test", test(), ["body", "data", "icon", "tag"]],
    ["unreadable", "Approve now", ["body", "data", "icon"]],
  ])("the %s notification carries exactly its own options", (_kind, text, keys) => {
    expect(Object.keys(notificationFor(parsePayload(text), fixed).options).sort()).toEqual(keys);
  });

  it("formats the expiry as hours and minutes in the given zone", () => {
    expect(clock(EXP, "en-GB", "UTC")).toBe("09:15");
    expect(clock(EXP, "en-GB", "Asia/Tokyo")).toBe("18:15");
  });
});

describe("the click and the notifications the page closes", () => {
  it("brings up the focused window, else a visible one, else the first", () => {
    const w = (focused: boolean, visibilityState: string, id: number) => ({ focused, visibilityState, id });
    expect(pickWindow([w(false, "hidden", 1), w(true, "visible", 2), w(false, "visible", 3)])?.id).toBe(2);
    expect(pickWindow([w(false, "hidden", 1), w(false, "visible", 3)])?.id).toBe(3);
    expect(pickWindow([w(false, "hidden", 1)])?.id).toBe(1);
    expect(pickWindow([])).toBeUndefined();
  });

  it("reads the request id only from an approval notification's own data", () => {
    expect(approvalIdOf({ kind: "approval", rid: RID })).toBe(RID);
    expect(approvalIdOf({ kind: "test" })).toBeUndefined();
    expect(approvalIdOf({ kind: "approval", rid: "x" })).toBeUndefined();
    expect(approvalIdOf(null)).toBeUndefined();
    expect(approvalIdOf("approval")).toBeUndefined();
  });
});
