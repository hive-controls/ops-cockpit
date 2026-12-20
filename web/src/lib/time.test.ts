import { describe, expect, it } from "vitest";
import { ageMs, formatAge, formatReportedAge, isFuture, noteServerDate, parseTime, serverNow, setServerOffset } from "./time";

describe("time", () => {
  it("parses and rejects", () => {
    expect(parseTime("2026-12-14T12:00:00Z")).toBe(Date.parse("2026-12-14T12:00:00Z"));
    expect(parseTime("nonsense")).toBeNull();
    expect(parseTime(undefined)).toBeNull();
    expect(parseTime("")).toBeNull();
  });
  it("reports a future timestamp as a negative age, and only beyond the tolerance as future", () => {
    const now = Date.parse("2026-12-14T12:00:00Z");
    expect(ageMs("2026-12-14T12:00:05Z", now)).toBe(-5000);
    expect(isFuture(ageMs("2026-12-14T12:00:05Z", now))).toBe(false);
    expect(isFuture(ageMs("2026-12-14T12:05:00Z", now))).toBe(true);
    expect(isFuture(null)).toBe(false);
  });
  it("derives the server clock offset from a Date header", () => {
    setServerOffset(0);
    noteServerDate("Mon, 14 Dec 2026 12:00:00 GMT", Date.parse("2026-12-14T09:00:00Z")); // the browser is 3 h behind
    expect(serverNow() - Date.now()).toBeGreaterThan(3 * 3_600_000 - 5000);
    noteServerDate("garbage"); // an unusable header changes nothing
    noteServerDate(null);
    expect(serverNow() - Date.now()).toBeGreaterThan(3 * 3_600_000 - 5000);
    setServerOffset(0);
  });
  it("formats ages in locale units", () => {
    expect(formatAge(30_000, "en")).toMatch(/30\s?sec/);
    expect(formatAge(12 * 60_000, "en")).toMatch(/12\s?min/);
    expect(formatAge(5 * 3_600_000, "en")).toMatch(/5\s?hr/);
    expect(formatAge(3 * 86_400_000, "en")).toMatch(/3\s?days?/);
  });
  it("words a report's age in whole units, with the unit boundaries exact", () => {
    const S = 1000;
    const M = 60 * S;
    const H = 60 * M;
    expect(formatReportedAge(0)).toBe("just now");
    expect(formatReportedAge(59 * S + 999)).toBe("just now");
    expect(formatReportedAge(60 * S)).toBe("1 min ago");
    expect(formatReportedAge(12 * M + 30 * S)).toBe("12 min ago");
    expect(formatReportedAge(59 * M + 59 * S)).toBe("59 min ago");
    expect(formatReportedAge(60 * M)).toBe("1 h ago");
    expect(formatReportedAge(2 * H - S)).toBe("1 h ago");
    expect(formatReportedAge(2 * H)).toBe("2 h ago");
    expect(formatReportedAge(24 * H - S)).toBe("23 h ago");
    expect(formatReportedAge(24 * H)).toBe("1 d ago");
  });
  it("never words a future timestamp as 'in N min': a wrong clock reads 'just now'", () => {
    expect(formatReportedAge(-3 * 60_000)).toBe("just now");
    expect(formatReportedAge(-1)).toBe("just now");
    expect(formatReportedAge(Number.NaN)).toBe("just now");
  });
});
