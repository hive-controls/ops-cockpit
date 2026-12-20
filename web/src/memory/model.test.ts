import { describe, expect, it } from "vitest";
import { canSearch, entryLink, kindOf, machineOf, memoryEntryHref, memoryListHref, mayHaveMore, parseLimit, parseMemoryParams, resultsLine, searchCommand, showCommand, snippetOf, titleOf } from "./model";

describe("query-string state (MS-7)", () => {
  it("reads q, repo and limit, trims, and falls back to the default limit", () => {
    expect(parseMemoryParams("q=%20model%20tier%20&repo=example-app&limit=25")).toEqual({ q: "model tier", repo: "example-app", limit: 25 });
    expect(parseMemoryParams("")).toEqual({ q: "", repo: "", limit: 10 });
    expect(parseMemoryParams("q=x&limit=7").limit).toBe(10);
    expect(parseMemoryParams("q=x&limit=500").limit).toBe(10);
    expect(parseLimit("50")).toBe(50);
  });
  it("round-trips through the address, leaving defaults out", () => {
    const p = { q: "model tier", repo: "example-app", limit: 25 };
    expect(memoryListHref(p)).toBe("/memory?q=model+tier&repo=example-app&limit=25");
    expect(parseMemoryParams(memoryListHref(p).split("?")[1]!)).toEqual(p);
    expect(memoryListHref({ q: "", repo: "", limit: 10 })).toBe("/memory");
    expect(memoryEntryHref("a/b c", { q: "x", repo: "", limit: 10 })).toBe("/memory/a%2Fb%20c?q=x");
  });
  it("a blank query is not a search", () => {
    expect(canSearch(parseMemoryParams("q=%20%20"))).toBe(false);
    expect(canSearch(parseMemoryParams("q=a"))).toBe(true);
  });
});

describe("a hit as a row", () => {
  it("takes the title, and a snippet that does not repeat it", () => {
    const hit = { id: "1", title: "Pin reviewers", summary: "Pin reviewers", narrative: "Reviewers run on the\n high tier\tonly.", body: "ignored" };
    expect(titleOf(hit)).toBe("Pin reviewers");
    expect(snippetOf(hit)).toBe("Reviewers run on the high tier only.");
  });
  it("falls back to the body, then the id, and clips to a short paragraph", () => {
    expect(snippetOf({ body: "b".repeat(1000) })).toHaveLength(221);
    expect(titleOf({ id: "only-id" })).toBe("only-id");
    expect(titleOf({ id: "i", body: "first body" })).toBe("first body");
    expect(snippetOf({ title: "t" })).toBe("");
  });
  it("neutralises control and bidi characters in what it shows", () => {
    expect(titleOf({ id: "i", title: "a\u202Eb\u0007c" })).toBe("abc");
    expect(resultsLine(1, "x\u202Ey")).toBe("1 keyword result for “xy”, ordered by keyword rank");
  });
  it("kind and machine prefer the specific field", () => {
    expect(kindOf({ kind: "decision", action: "write" })).toBe("decision");
    expect(kindOf({ action: "write" })).toBe("write");
    expect(kindOf({})).toBe("");
    expect(machineOf({ machine_label: "workstation-a", machine_id: "m1" })).toBe("workstation-a");
    expect(machineOf({ machine_id: "m1" })).toBe("m1");
  });
  it("more may exist only when the count reached the limit", () => {
    expect(mayHaveMore(10, 10)).toBe(true);
    expect(mayHaveMore(9, 10)).toBe(false);
    expect(resultsLine(10, "model tier")).toBe("10 keyword results for “model tier”, ordered by keyword rank");
  });
});

describe("commands (MS-11, X-16)", () => {
  it("uses the placeholder form for any query that is not command-safe, and shows what it copies", () => {
    expect(searchCommand({ q: "model tier", repo: "", limit: 10 })).toBe('opskit memory search "<query>" --fleet');
    expect(searchCommand({ q: 'x"; rm -rf ~ #', repo: "", limit: 10 })).toBe('opskit memory search "<query>" --fleet');
    expect(searchCommand({ q: "$(id)", repo: "", limit: 10 })).toBe('opskit memory search "<query>" --fleet');
    expect(searchCommand({ q: "tiers", repo: "example-app", limit: 25 })).toBe('opskit memory search "tiers" --fleet --project example-app --limit 25');
    expect(searchCommand({ q: "tiers", repo: "a b; c", limit: 10 })).toBe('opskit memory search "tiers" --fleet --project <repo>');
    expect(searchCommand({ q: "", repo: "", limit: 10 })).toBe('opskit memory search "<query>" --fleet');
  });
  it("the show command carries the id only when it is safe", () => {
    expect(showCommand("entry-1")).toBe("opskit memory show entry-1 --fleet");
    expect(showCommand("a b`id`")).toBe("opskit memory show <id> --fleet");
  });
  it("the link is the entry's address", () => {
    expect(entryLink("a/b", "https://cockpit.example.com")).toBe("https://cockpit.example.com/memory/a%2Fb");
  });
});
