import { describe, expect, it } from "vitest";
import { commandArg, httpsLink, operatorText, shortCommit, stripFormatChars } from "./text";

describe("operator text (X-17)", () => {
  it("strips bidi overrides, zero-width and control characters", () => {
    expect(stripFormatChars("a\u202Eb\u200Bc\u0007d\u2028e")).toBe("abcde");
  });
  it("truncates at 40 code points with an ellipsis and keeps the full value", () => {
    const t = operatorText("x".repeat(200));
    expect(Array.from(t.shown)).toHaveLength(41);
    expect(t.shown.endsWith("…")).toBe(true);
    expect(t.full).toHaveLength(200);
    expect(t.truncated).toBe(true);
  });
  it("does not split a surrogate pair", () => {
    const t = operatorText("😀".repeat(50));
    expect(Array.from(t.shown)[0]).toBe("😀");
    expect(t.shown.endsWith("…")).toBe(true);
  });
  it("leaves short text alone", () => {
    expect(operatorText("Build host")).toEqual({ shown: "Build host", full: "Build host", truncated: false });
  });
});

describe("TerminalCommand argument rule (X-16)", () => {
  const hostile = ['x"; rm -rf ~ #', "$(touch pwned)", "line\nbreak", "`id`", "has space", "a;b", "", "x".repeat(129), "a|b", "a&b", "a'b", "a\\b", "<x>"];
  it.each(hostile)("replaces %j with the placeholder", (v) => {
    expect(commandArg(v, "<machine-id>")).toBe("<machine-id>");
  });
  it("uses the placeholder when there is no value", () => {
    expect(commandArg(undefined, "<project>")).toBe("<project>");
  });
  it.each(["host-01", "a.b_c:d/e", "A9", "x".repeat(128)])("accepts %s", (v) => {
    expect(commandArg(v, "<p>")).toBe(v);
  });
});

describe("links and commits", () => {
  it("offers only https links and names the host", () => {
    expect(httpsLink("https://releases.example.com/a/b")).toEqual({ href: "https://releases.example.com/a/b", host: "releases.example.com" });
    for (const bad of ["http://releases.example.com", "javascript:alert(1)", "data:text/html,x", "//x.example", "not a url", "", undefined, "https://"]) {
      expect(httpsLink(bad)).toBeNull();
    }
  });
  it("shortens a commit to seven characters", () => {
    expect(shortCommit("a1b2c3d4e5f6")).toBe("a1b2c3d");
    expect(shortCommit("")).toBeUndefined();
    expect(shortCommit(undefined)).toBeUndefined();
  });
});
