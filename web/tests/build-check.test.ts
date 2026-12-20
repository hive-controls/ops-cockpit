// The build-time check is itself tested: each rule has a negative control, and
// a real build (when present) must pass.
import { existsSync, mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { afterEach, describe, expect, it } from "vitest";
import { BUDGET, checkDist, FIXTURE_MARKER } from "../scripts/check-lib.mjs";
import { FIXTURE_MARKER as TEST_MARKER } from "./fixtures";

const dirs: string[] = [];
afterEach(() => {
  while (dirs.length) rmSync(dirs.pop()!, { recursive: true, force: true });
});
function build(files: Record<string, string>): string {
  const d = mkdtempSync(join(tmpdir(), "cockpit-dist-"));
  dirs.push(d);
  for (const [name, body] of Object.entries(files)) {
    mkdirSync(join(d, name, ".."), { recursive: true });
    writeFileSync(join(d, name), body);
  }
  return d;
}
const GOOD_HTML = '<!doctype html><html><head><script type="module" src="/assets/a.js"></script><link rel="stylesheet" href="/assets/a.css"></head><body><div id="root"></div></body></html>';
const good = { "index.html": GOOD_HTML, "assets/a.js": "console.log(1)", "assets/a.css": "body{margin:0}" };

describe("build check", () => {
  it("the test fixtures and the check agree on the marker", () => {
    expect(TEST_MARKER).toBe(FIXTURE_MARKER);
  });
  it("passes a clean build", () => {
    expect(checkDist(build(good)).problems).toEqual([]);
  });
  it.each([
    ["an inline style attribute in html", { "index.html": GOOD_HTML.replace("<div", '<div style="color:red"') }, /inline style=/],
    ["a <style> element in html", { "index.html": GOOD_HTML.replace("</head>", "<style>a{}</style></head>") }, /<style> element/],
    ["an inline script", { "index.html": GOOD_HTML.replace("</body>", "<script>alert(1)</script></body>") }, /inline <script>/],
    ["an inline event handler", { "index.html": GOOD_HTML.replace("<div", '<div onclick="x()"') }, /event-handler/],
    ["a third-party stylesheet", { "index.html": GOOD_HTML.replace("/assets/a.css", "https://cdn.example.net/a.css") }, /third-party origin/],
    ["an injected <style> in js", { "assets/a.js": 'document.head.append(Object.assign(document.createElement("div"),{innerHTML:"<style>a{}</style>"}))' }, /<style> tag literal/],
    ["setAttribute('style')", { "assets/a.js": 'el.setAttribute("style","x")' }, /setAttribute/],
    ["markup with style= in js", { "assets/a.js": 'el.innerHTML = "<div style=\\"x\\">"' }, /style= attribute/],
    ["a third-party origin in js", { "assets/a.js": 'fetch("https://telemetry.example.net/x")' }, /third-party origin/],
    ["an @import in css", { "assets/a.css": '@import "x.css";' }, /@import/],
    ["a web font", { "assets/a.css": "@font-face{font-family:x}" }, /web font/],
    ["fixture data in the bundle (X-8)", { "assets/a.js": `const m = "${FIXTURE_MARKER}-build-01"` }, /fixture marker/],
  ])("rejects %s", (_name, override, pattern) => {
    const { problems } = checkDist(build({ ...good, ...override }));
    expect(problems.join("\n")).toMatch(pattern);
  });
  it("rejects a missing build", () => {
    expect(checkDist(join(tmpdir(), "no-such-cockpit-dist")).problems).not.toEqual([]);
  });
  it("rejects a bundle over the size budget", () => {
    // Incompressible data, so gzip cannot rescue it.
    let s = "";
    for (let i = 0; i < BUDGET.jsInitial * 2; i++) s += String.fromCharCode(33 + ((i * 7919) % 90) + ((i >> 3) % 5));
    const rand = Array.from({ length: BUDGET.jsInitial + 4096 }, () => Math.random().toString(36).slice(2)).join("");
    expect(checkDist(build({ ...good, "assets/a.js": rand + s.slice(0, 10) })).problems.join()).toMatch(/budget/);
  });
  const incompressible = (bytes: number) => Array.from({ length: bytes }, () => Math.random().toString(36).slice(2)).join("").slice(0, bytes * 1.4);
  it("a route chunk loaded on demand has its own, smaller budget; only what index.html loads counts as initial", () => {
    const lazyOk = build({ ...good, "assets/rooms.js": incompressible(30 * 1024) });
    expect(checkDist(lazyOk).problems).toEqual([]);
    const lazyBig = build({ ...good, "assets/rooms.js": incompressible(BUDGET.jsRoute + 8 * 1024) });
    expect(checkDist(lazyBig).problems.join()).toMatch(/rooms\.js: route chunk is \d+ bytes gzipped, over the 40960 budget/);
    // The same bytes in the entry are not a route chunk: they count against the initial budget alone.
    expect(checkDist(build({ ...good, "assets/a.js": incompressible(BUDGET.jsRoute + 8 * 1024) })).problems).toEqual([]);
  });
  it("the real build (when one exists) passes", () => {
    const real = join(__dirname, "..", "..", "internal", "web", "dist");
    if (!existsSync(join(real, "index.html"))) return; // run `npm run build` first; CI always does
    const { problems } = checkDist(real);
    expect(problems).toEqual([]);
  });
});
