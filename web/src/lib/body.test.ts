import { describe, expect, it } from "vitest";
import { MAX_LINKS, collapse, firstLines, lineCount, parseBody, structuredJson } from "./body";
import { bodyText, clip } from "./text";

describe("bodyText", () => {
  it("keeps line feeds and tabs, normalises CRLF, and drops other control and format characters", () => {
    expect(bodyText("a\r\nb\rc\td\u0007e\u202Ef\u200Bg\u2028h")).toBe("a\nb\nc\tdefgh");
  });
  it("keeps the zero-width joiner and non-joiner: they spell emoji families and Persian", () => {
    const family = "👨\u200D👩\u200D👧";
    const persian = "می\u200Cخواهم";
    expect(bodyText(`${family} ${persian}`)).toBe(`${family} ${persian}`);
    expect(bodyText("a\u2060b\uFEFFc\u202Ed\u2066e")).toBe("abcde"); // every other format character still goes
  });
});

describe("clip", () => {
  it("collapses whitespace and clips on a code point boundary", () => {
    expect(clip("one\n\n two\tthree", 100)).toBe("one two three");
    const c = clip("😀".repeat(50), 10);
    expect(Array.from(c)).toHaveLength(11);
    expect(c.endsWith("…")).toBe(true);
  });
});

describe("parseBody", () => {
  it("returns plain text as one inert segment, markup untouched", () => {
    expect(parseBody('<img src=x onerror="alert(1)"> <script>x</script>')).toEqual([{ kind: "text", text: '<img src=x onerror="alert(1)"> <script>x</script>' }]);
  });
  it("splits a fenced block out of the text", () => {
    expect(parseBody("before\n```sh\nls -la\n```\nafter")).toEqual([
      { kind: "text", text: "before" },
      { kind: "code", text: "ls -la" },
      { kind: "text", text: "after" },
    ]);
  });
  it("leaves an unterminated fence as text", () => {
    expect(parseBody("```\nnever closed")).toEqual([{ kind: "text", text: "```\nnever closed" }]);
  });
  it("offers Open only for http(s) URLs, showing the host the browser will use", () => {
    const s = parseBody("see https://docs.example.com/a?b=1, and javascript:alert(1) and data:text/html,x and http://[::1]:8080/p");
    const links = s.filter((x) => x.kind === "link");
    expect(links.map((l) => (l.kind === "link" ? l.host : ""))).toEqual(["docs.example.com", "[::1]:8080"]);
    expect(links[0]).toMatchObject({ text: "https://docs.example.com/a?b=1", href: "https://docs.example.com/a?b=1" });
    expect(s.map((x) => (x.kind === "text" ? x.text : x.text)).join("")).toContain("javascript:alert(1)");
  });
  it("offers no link for a URL with credentials: its text can name one host while the user info hides another", () => {
    for (const body of ["https://good.example.com@evil.example.net/x", "https://user:pass@docs.example.com/", "http://:pw@docs.example.com/"]) {
      const s = parseBody(body);
      expect(s.filter((x) => x.kind === "link"), body).toEqual([]);
      expect(s.map((x) => x.text).join(""), body).toBe(body); // still shown, as text
    }
  });
  it("keeps a closing bracket that closes one inside the URL, and drops one that does not", () => {
    const link = (body: string) => parseBody(body).find((x) => x.kind === "link");
    expect(link("https://en.example.org/wiki/Foo_(bar)")).toMatchObject({ text: "https://en.example.org/wiki/Foo_(bar)", href: "https://en.example.org/wiki/Foo_(bar)" });
    expect(link("see https://en.example.org/wiki/Foo_(bar).")).toMatchObject({ text: "https://en.example.org/wiki/Foo_(bar)" });
    expect(link("(see https://en.example.org/wiki/Foo)")).toMatchObject({ text: "https://en.example.org/wiki/Foo" });
    expect(link("https://example.org/a[1]")).toMatchObject({ text: "https://example.org/a[1]" });
    expect(link("[https://example.org/a]")).toMatchObject({ text: "https://example.org/a" });
    expect(link("https://example.org/a_(b))")).toMatchObject({ text: "https://example.org/a_(b)" });
  });
  it("ZWJ and ZWNJ inside a URL: detection ignores them, and the host shown is the host the browser navigates to", () => {
    for (const body of ["https://exa\u200Dmple.com/p", "https://exa\u200Cmple.com/p", "https://\u200Dexample.com\u200C/p\u200D", "ht\u200Dtps://example.com/p"]) {
      const l = parseBody(`open ${body} now`).find((x) => x.kind === "link");
      expect(l, body).toBeDefined();
      if (l?.kind !== "link") continue;
      expect(new URL(l.href).host, body).toBe(l.host); // shown host == navigated host
      expect(l.host).toBe("example.com");
      expect(l.href).toBe("https://example.com/p");
      expect(l.href).not.toMatch(/[\u200C\u200D]/);
    }
    // The text around the link is untouched: the joiners stay in what is displayed.
    const all = parseBody("a\u200Db https://exa\u200Dmple.com/p c\u200Cd");
    expect(all.map((x) => x.text).join("")).toBe("a\u200Db https://exa\u200Dmple.com/p c\u200Cd");
  });
  it("caps the number of links", () => {
    const body = Array.from({ length: MAX_LINKS + 5 }, (_, i) => `https://e${i}.example.com/`).join(" ");
    expect(parseBody(body).filter((x) => x.kind === "link")).toHaveLength(MAX_LINKS);
  });
  it("strips bidi overrides before anything is recognised", () => {
    expect(parseBody("a\u202Eb")).toEqual([{ kind: "text", text: "ab" }]);
  });
});

describe("collapse (by lines and by characters)", () => {
  it("cuts at 60 lines, as before", () => {
    const text = Array.from({ length: 100 }, (_, i) => `l${i}`).join("\n");
    const c = collapse(text, 60, 8000);
    expect(c).toMatchObject({ cut: true, byLines: true, lines: 100 });
    expect(c.shown.split("\n")).toHaveLength(60);
  });
  it("cuts one unbroken 128 KiB token at the character limit, without splitting a surrogate pair", () => {
    const c = collapse("x".repeat(128 * 1024), 60, 8000);
    expect(c).toMatchObject({ cut: true, byLines: false, lines: 1, chars: 131072 });
    expect(c.shown).toHaveLength(8000);
    const emoji = collapse("😀".repeat(9000), 60, 8001); // an odd limit lands inside a pair
    expect(emoji.shown.length % 2).toBe(0);
    expect(emoji.shown.endsWith("😀")).toBe(true);
  });
  it("leaves a short text alone", () => {
    expect(collapse("a\nb", 60, 8000)).toMatchObject({ cut: false, shown: "a\nb" });
  });
});

describe("lines", () => {
  it("counts and cuts", () => {
    expect(lineCount("")).toBe(0);
    expect(lineCount("a\nb")).toBe(2);
    expect(firstLines("a\nb\nc", 2)).toEqual({ shown: "a\nb", total: 3, cut: true });
    expect(firstLines("a\nb", 2).cut).toBe(false);
  });
});

describe("structuredJson", () => {
  it("pretty-prints objects and arrays only", () => {
    expect(structuredJson('{"a":1}')).toBe('{\n  "a": 1\n}');
    expect(structuredJson("[1,2]")).toBe("[\n  1,\n  2\n]");
    expect(structuredJson("42")).toBeNull();
    expect(structuredJson('"str"')).toBeNull();
    expect(structuredJson("{not json")).toBeNull();
    expect(structuredJson(undefined)).toBeNull();
  });
});
