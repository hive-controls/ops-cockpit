// The port of the server's mention rule against the cases the server's own Go test runs (one shared file).
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { createElement } from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { describe, expect, it } from "vitest";
import { effectLine } from "./model";
import { annotate } from "./Transcript";
import { isHandle, mentionSpans, parseMentions, typingMention } from "./mentions";

const CASES = JSON.parse(readFileSync(join(__dirname, "../../../internal/rooms/testdata/mentions.json"), "utf8")) as { text: string; want: string[] }[];

describe("mentions: the same cases as the server's parseMentions (internal/rooms/testdata/mentions.json)", () => {
  it("has the cases", () => expect(CASES.length).toBeGreaterThan(30));
  for (const c of CASES) it(JSON.stringify(c.text), () => expect(parseMentions(c.text)).toEqual(c.want));
});

describe("positions and typing", () => {
  it("a mention's span covers the '@' and the handle, not a trailing dash", () => {
    const text = "ask @Alpha- now";
    const [m] = mentionSpans(text);
    expect(text.slice(m!.start, m!.end)).toBe("@Alpha");
    expect(m!.handle).toBe("alpha");
  });
  it("a handle being typed follows the same start rule, and not inside code", () => {
    expect(typingMention("hello @al")).toEqual({ start: 6, query: "al" });
    expect(typingMention("@")).toEqual({ start: 0, query: "" });
    expect(typingMention("mail a@al")).toBeNull();
    expect(typingMention("x/@al")).toBeNull();
    expect(typingMention("`@al")).not.toBeNull(); // an unterminated backtick is not code yet
    expect(typingMention("```\n@al")).toBeNull();
  });
  it("a seat handle has the server's form", () => {
    for (const ok of ["ab", "a-b", "scout", "x".repeat(40)]) expect(isHandle(ok)).toBe(true);
    for (const bad of ["a", "-ab", "ab-", "Ab", "a_b", "x".repeat(41), ""]) expect(isHandle(bad)).toBe(false);
  });
});

describe("every reader of a mention uses the one rule", () => {
  const seat = { handle: "alpha", state: "idle" } as never;
  const effect = (text: string) => effectLine({ text, members: [seat], budget: undefined, used: undefined, paused: false });
  it("the effect line starts nothing for a handle quoted as code, and one turn for '@alpha-'", () => {
    expect(effect("use `@alpha` as the handle").starts).toEqual([]);
    expect(effect("```\n@alpha\n```").text).not.toMatch(/not in this room/);
    expect(effect("@alpha- and").starts).toEqual(["alpha"]);
    expect(effect("npm i @types/node").text).toBe("No seat will take a turn.");
  });
  it("the transcript marks only what the server would read as a mention", () => {
    const marked = (text: string) => renderToStaticMarkup(createElement("p", null, annotate(text, () => false, () => {})));
    expect(marked("ask @alpha now")).toContain('class="mention"');
    expect(marked("use `@alpha` here")).not.toContain("mention");
    expect(marked("@types/node and see @bob_x")).not.toContain("mention");
  });
});
