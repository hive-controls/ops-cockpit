import { describe, expect, it } from "vitest";
import { busListHref, busMessageHref, filterWords, getCommand, includeReadApplies, inboxCommand, loadedLine, needsNotice, parseBusParams, party, projectSuggestions, statusView, validProject } from "./model";

const NOW = Date.parse("2026-12-14T12:00:00Z");

describe("filters in the address", () => {
  it("defaults to open, all projects, read messages not included", () => {
    expect(parseBusParams("")).toEqual({ project: "", status: "open", includeRead: false });
  });
  it("round-trips and omits defaults", () => {
    const f = { project: "example-app", status: "done", includeRead: true };
    expect(busListHref(f)).toBe("/bus?project=example-app&status=done&read=1");
    expect(parseBusParams("project=example-app&status=done&read=1")).toEqual(f);
    expect(busListHref({ project: "", status: "open", includeRead: false })).toBe("/bus");
    expect(busMessageHref("m 1", { project: "p", status: "open", includeRead: false })).toBe("/bus/m%201?project=p");
  });
  it("an unknown status becomes the default instead of reaching the server", () => {
    expect(parseBusParams("status=nonsense").status).toBe("open");
  });
  it("include_read has an effect only on open and unread", () => {
    expect(includeReadApplies("open")).toBe(true);
    expect(includeReadApplies("unread")).toBe(true);
    for (const s of ["in_progress", "done", "failed", "all"]) expect(includeReadApplies(s)).toBe(false);
  });
  it("a project must be one the server accepts", () => {
    expect(validProject("")).toBe(true);
    expect(validProject("example-app_1.x:y@z+q~")).toBe(true);
    for (const bad of ["has space", "a/b", "..", ".", "x".repeat(129), "<b>", "a;b"]) expect(validProject(bad)).toBe(false);
  });
});

describe("status (BI-4, BI-5)", () => {
  it("reads each known status", () => {
    expect(statusView({ status: "unread" }, NOW).word).toBe("Unread");
    expect(statusView({ status: "done" }, NOW).kind).toBe("done");
    expect(statusView({ status: "failed" }, NOW).kind).toBe("failed");
    expect(statusView({ status: "in_progress", lease_until: "2026-12-14T12:30:00Z" }, NOW).kind).toBe("in-progress");
  });
  it("an in_progress message past its lease is called lease expired, as derived", () => {
    const v = statusView({ status: "in_progress", lease_until: "2026-12-14T11:59:00Z" }, NOW);
    expect(v).toMatchObject({ kind: "lease-expired", word: "Lease expired (derived)" });
  });
  it("an in_progress message with no lease is not called expired", () => {
    expect(statusView({ status: "in_progress" }, NOW).kind).toBe("in-progress");
  });
  it("an unknown status is kept verbatim, no status is not reported", () => {
    expect(statusView({ status: "weird<b>" }, NOW)).toEqual({ kind: "unrecognised", word: "Unrecognized status", raw: "weird<b>" });
    expect(statusView({}, NOW).kind).toBe("not-reported");
  });
});

describe("words and commands", () => {
  it("counts only what is loaded", () => {
    expect(loadedLine([{ id: "a", to_project: "p", subject: "s", status: "unread" }, { id: "b", to_project: "p", subject: "s", status: "unread", read_at: "2026-12-14T11:00:00Z" }, { id: "c", to_project: "p", subject: "s", status: "done" }])).toBe("1 unread of 3 loaded");
  });
  it("names the active filters", () => {
    expect(filterWords({ project: "", status: "open", includeRead: false })).toEqual({ status: "open messages", project: "all projects", read: "read messages not included" });
    expect(filterWords({ project: "p", status: "all", includeRead: true })).toEqual({ status: "messages of every status", project: "project p", read: "" });
  });
  it("the untrusted-content notice fails closed: every kind but note and ack carries it", () => {
    for (const k of ["handoff", "decision", "alert", "Alert", "ALERT", "Note", "custom-kind", "", " note", "<b>x</b>", undefined]) expect(needsNotice(k), String(k)).toBe(true);
    for (const k of ["note", "ack"]) expect(needsNotice(k), k).toBe(false);
  });
  it("commands carry a value only when it is command-safe", () => {
    expect(inboxCommand({ project: "", status: "open", includeRead: false })).toBe('opskit bus inbox --project "" --status open');
    expect(inboxCommand({ project: "example-app", status: "failed", includeRead: true })).toBe("opskit bus inbox --project example-app --status failed");
    expect(inboxCommand({ project: "example-app", status: "unread", includeRead: true })).toBe("opskit bus inbox --project example-app --status unread --include-read");
    expect(inboxCommand({ project: 'x"; rm -rf ~ #', status: "open", includeRead: false })).toBe('opskit bus inbox --project <project> --status open');
    expect(getCommand("msg-1")).toBe("opskit bus get msg-1");
    expect(getCommand("a b$(id)")).toBe("opskit bus get <message-id>");
  });
  it("suggests the repo slugs of the inventories, unique and valid", () => {
    expect(projectSuggestions([["b", "a"], ["a", "bad slug", ""]])).toEqual(["a", "b"]);
  });
  it("shows sender and recipient", () => {
    expect(party("svc-a", "reviewer")).toBe("svc-a/reviewer");
    expect(party("svc-a", undefined)).toBe("svc-a");
    expect(party(undefined, undefined)).toBe("");
  });
});
