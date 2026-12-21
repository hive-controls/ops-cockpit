import { describe, expect, it } from "vitest";
import { clockNote, decisionWords, deniedAtMachine, formatCountdown, hintsOf, isAdminUpload, lifeEnd, printableAscii, sentLine, statusWords, enrolmentEnd } from "./model";
import { exampleApproval } from "../../tests/approvalsFixtures";

const at = (iso: string) => Date.parse(iso);

describe("the page's own count", () => {
  it("ends at expires_at when that comes first", () => {
    expect(lifeEnd({ expires_at: "2026-01-01T00:05:00Z", received_at: "2026-01-01T00:00:00Z" })).toBe(at("2026-01-01T00:05:00Z"));
  });
  it("ends at received_at plus 900 s when that comes first (a machine clock far ahead)", () => {
    expect(lifeEnd({ expires_at: "2026-01-01T01:00:00Z", received_at: "2026-01-01T00:00:00Z" })).toBe(at("2026-01-01T00:15:00Z"));
  });
  it("an enrolment uses its own 600 s", () => {
    expect(enrolmentEnd({ expires_at: "2026-01-01T01:00:00Z", received_at: "2026-01-01T00:00:00Z" })).toBe(at("2026-01-01T00:10:00Z"));
  });
  it("reads m:ss, rounding up and never below zero", () => {
    expect(formatCountdown(299_001)).toBe("5:00");
    expect(formatCountdown(59_000)).toBe("0:59");
    expect(formatCountdown(1)).toBe("0:01");
    expect(formatCountdown(-5)).toBe("0:00");
  });
});

describe("the clock note", () => {
  it("is quiet within 30 s", () => {
    expect(clockNote({ created_at: "2026-01-01T00:00:00Z", received_at: "2026-01-01T00:00:29Z" })).toBeNull();
    expect(clockNote({ created_at: "2026-01-01T00:00:29Z", received_at: "2026-01-01T00:00:00Z" })).toBeNull();
  });
  it("says the machine clock is ahead when it made the request after the server got it", () => {
    expect(clockNote({ created_at: "2026-01-01T00:01:00Z", received_at: "2026-01-01T00:00:00Z" })).toMatch(/about 60 s ahead/);
  });
  it("cannot tell a clock behind from a late upload, and says so", () => {
    expect(clockNote({ created_at: "2026-01-01T00:00:00Z", received_at: "2026-01-01T00:02:00Z" })).toMatch(/may be behind .* or the upload was late/);
  });
});

describe("the hints (contract 1.10)", () => {
  it("are passed on as given, in order", () => {
    expect(hintsOf(exampleApproval({ rp_id: "cockpit.example.test", credential_ids: ["AQID", "BAUG"] }))).toEqual({ rpId: "cockpit.example.test", credentialIds: ["AQID", "BAUG"] });
  });
  it("are missing for a request stored before 1.10", () => {
    expect(hintsOf(exampleApproval({ rp_id: "", credential_ids: [] }))).toBeNull();
    expect(hintsOf(exampleApproval({ rp_id: "" }))).toBeNull();
    expect(hintsOf(exampleApproval({ credential_ids: [] }))).toBeNull();
    expect(hintsOf(exampleApproval({ credential_ids: null }))).toBeNull();
  });
});

describe("words", () => {
  it("marks an admin upload", () => {
    expect(isAdminUpload(exampleApproval({ uploader: "admin" }))).toBe(true);
    expect(isAdminUpload(exampleApproval())).toBe(false);
  });
  it("names the failed check", () => {
    expect(statusWords({ state: "rejected", check: "V5" })).toBe("rejected by the machine (check V5)");
    expect(statusWords({ state: "rejected", check: "V1" })).toMatch(/V1.*expired at the machine/);
    expect(statusWords({ state: "applied" })).toMatch(/^applied/);
    expect(statusWords({ state: "consumed" })).toMatch(/^consumed/);
  });
  it("tells a refusal at the machine from a person's", () => {
    const m = exampleApproval({ state: "denied", machine_status: [{ state: "denied", at: "2026-01-01T00:00:00Z" }] });
    expect(deniedAtMachine(m)).toBe(true);
    expect(decisionWords(m)).toBe("refused at the machine's terminal");
    expect(decisionWords(exampleApproval({ state: "denied", reason: "no" }))).toBe("refused by a person");
  });
  it("says what the machine reported after this page sent", () => {
    expect(sentLine(exampleApproval({ state: "approved" }))).toBe("Sent; waiting for M1 to check it.");
    expect(sentLine(exampleApproval({ state: "rejected", machine_status: [{ state: "rejected", check: "V7", at: "x" }] }))).toBe("M1 reported: rejected by the machine (check V7).");
  });
  it("printable ASCII is the contract's rule for a command", () => {
    expect(printableAscii("git push --force origin main")).toBe(true);
    expect(printableAscii("a‮b")).toBe(false);
    expect(printableAscii("tab\there")).toBe(false);
    expect(printableAscii("")).toBe(false);
  });
});
