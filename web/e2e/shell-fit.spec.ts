// The shell with large text, against the REAL server: at 320, 360 and 390 px wide, 700 and 560 px high, with the root
// font at 100, 150 and 200 %, on Fleet, in a room (the composer in view) and on a long page (Fleet's repositories),
// the shell's own bars (the header and the bottom nav, where they stick) leave at least 45 % of the height free at every
// scroll position; the page is not wider than the screen; no nav label is broken inside a word, and with the shell tight
// none is shown on a phone; the current page's mark is on screen and the nav's links are at least 44 px; axe finds nothing
// serious; and the shell's fit (useShellFit) does not change while the page is scrolled to the end and back. A room's own
// sticky title and composer are not counted (they are Rooms' design, not the shell's); a room at 100 % is as on main.
// More cases: a wide font with tall lines, so that the header ends below the nav's top as the CI runner's fonts made it,
// on any machine; the same fit on every load (the live chip's word does not move the header); a pinch zoom does not
// change the fit; and a height that moves to and fro across the threshold does not flip it (the 40 % way back).
//
// COCKPIT_E2E_SHELL_SHOTS, when set, names a folder for screenshots.
import AxeBuilder from "@axe-core/playwright";
import { randomBytes } from "node:crypto";
import { mkdirSync } from "node:fs";
import { join } from "node:path";
import { expect, test, type Page } from "@playwright/test";
import { SCENARIO_MACHINE } from "../tests/roomsScenario";
import { origin, serverAt } from "./harness";
import { call, ok, startReal, type Real } from "./realServer";

const PORT = 15; // not one of the config's servers: this file owns port 15 (harness.ts origin)
test.use(serverAt(PORT));
test.describe.configure({ mode: "serial" });

const SHOTS = process.env.COCKPIT_E2E_SHELL_SHOTS;
const MIN_FREE = 0.45;

let real: Real;
let room = "";
test.beforeAll(async () => {
  test.setTimeout(240_000);
  real = await startReal(origin(PORT));
  // Fleet: one machine with forty repositories (a long page of them).
  const repos = Array.from({ length: 40 }, (_, i) => ({ slug: `example-repo-${String(i).padStart(2, "0")}`, exists: true }));
  const pushed = await call(real.machine, "POST", "/v1/fleet/nodes", { label: "shell-host", inventory: { version: 1, os: "linux", arch: "amd64", collected_at: new Date().toISOString(), repos } });
  expect(pushed.status, `push: ${JSON.stringify(pushed.json)}`).toBe(204);
  // Rooms: two seats in a room with a few messages.
  for (const handle of ["scout", "ranger"]) {
    await ok(call(real.machine, "POST", "/v1/rooms/seats/take", { handle, repo: `repo-${handle}`, machine_id: SCENARIO_MACHINE, runtime: "claude", session_id: `session-${handle}`, wake_kind: "poll" }), `take ${handle}`);
  }
  room = String((await ok(call(real.human, "POST", "/v1/rooms/owner/create", { name: "Shell talk", members: ["scout", "ranger"] }), "create")).room);
  for (let i = 0; i < 6; i++) {
    const seat = i % 2 ? "ranger" : "scout";
    await ok(call(real.machine, "POST", "/v1/rooms/post", { room, seat, id: `${seat}-${randomBytes(4).toString("hex")}`, text: `Message ${i}: a line long enough to wrap at a phone's width with large text.` }), "post");
  }
});
test.afterAll(async () => {
  await real?.stop();
});

const pages = () => [
  { name: "fleet", path: "/fleet", current: "Fleet", ready: (p: Page) => p.getByText("shell-host").filter({ visible: true }).first() },
  { name: "room", path: `/rooms/${room}`, current: "Rooms", ready: (p: Page) => p.getByRole("combobox", { name: "Message to the room" }) },
  { name: "repos", path: "/fleet/repos", current: "Fleet", ready: (p: Page) => p.getByText("example-repo-39").filter({ visible: true }).first() },
];

async function load(page: Page, path: string, width: number, height: number, pct: number, wide = false) {
  await page.context().addCookies(real.cookies);
  await page.setViewportSize({ width, height });
  await page.goto(path);
  await page.evaluate(
    ([p, w]) => {
      document.documentElement.style.fontSize = `${p}%`;
      if (w) {
        // A wide font with tall lines for the whole page, as a fallback font can be, through the CSSOM on <html> (the
        // page's CSP refuses a style element, not this): the font token every text uses, and a letter spacing and a line
        // height that every element inherits.
        document.documentElement.style.setProperty("--font-sans", '"Courier New", monospace');
        document.documentElement.style.letterSpacing = "0.1em";
        document.documentElement.style.lineHeight = "3";
      }
    },
    [pct, wide] as const,
  );
}

interface Scan {
  minFree: number;
  at: string;
  fits: string[];
  flips: number;
  height: number;
}

/** How far the page is wider than the screen, and the innermost elements that reach past its right edge. */
const sideways = (page: Page) =>
  page.evaluate(() => {
    const W = document.documentElement.clientWidth;
    const past = (e: Element) => e.getBoundingClientRect().right > W + 0.5;
    const who = [...document.querySelectorAll("body *")]
      .filter((e) => past(e) && ![...e.children].some(past))
      .slice(0, 5)
      .map((e) => `${e.tagName.toLowerCase()}.${e.className} "${(e.textContent ?? "").slice(0, 30)}"`);
    return { over: document.documentElement.scrollWidth - W, who: who.join("; ") };
  });

/** Scrolls the page to its end and back in steps of a third of the height, reading every frame what sticks where and the shell's fit. */
const scan = (page: Page) =>
  page.evaluate(
    () =>
      new Promise<Scan>((done) => {
        const H = document.documentElement.clientHeight;
        const shell = document.querySelector(".shell")!;
        // The shell's own bars only: a page's own sticky parts (a room's title and composer) are the page's design.
        const bars = () => [...document.querySelectorAll<HTMLElement>(".shell__header, .shell__nav")].filter((e) => ["sticky", "fixed"].includes(getComputedStyle(e).position));
        const free = () => {
          // A bar counts where it is drawn at its own offset (the header at the top, the nav at the bottom), so stuck there.
          let top = 0;
          let bottom = H;
          const names: string[] = [];
          for (const e of bars()) {
            const cs = getComputedStyle(e);
            const r = e.getBoundingClientRect();
            if (cs.visibility === "hidden" || r.height === 0 || r.bottom <= 0 || r.top >= H) continue;
            const t = parseFloat(cs.top);
            const b = parseFloat(cs.bottom);
            if (cs.top !== "auto" && Math.abs(r.top - t) <= 1 && r.bottom > top) {
              top = Math.min(r.bottom, H);
              names.push(`top ${e.className}`);
            }
            if (cs.bottom !== "auto" && Math.abs(H - r.bottom - b) <= 1 && r.top < bottom) {
              bottom = Math.max(r.top, 0);
              names.push(`bottom ${e.className}`);
            }
          }
          return { free: Math.max(0, bottom - top), top, bottom, names };
        };
        const max = () => document.documentElement.scrollHeight - H;
        const steps: number[] = [];
        for (let y = 0; y < max(); y += H / 3) steps.push(y);
        steps.push(max());
        for (const y of [...steps].reverse()) steps.push(y);
        const fits: string[] = [];
        let flips = 0;
        let last = shell.getAttribute("data-fit");
        fits.push(String(last));
        let minFree = Infinity;
        let at = "";
        let i = 0;
        let frames = 0;
        const frame = () => {
          const fit = shell.getAttribute("data-fit");
          if (fit !== last) {
            flips++;
            fits.push(`${fit} at ${Math.round(scrollY)}`);
            last = fit;
          }
          frames++;
          if (frames % 3 === 0) {
            const f = free();
            if (f.free < minFree) {
              minFree = f.free;
              at = `scroll ${Math.round(scrollY)}: top ${Math.round(f.top)}, bottom ${Math.round(f.bottom)} (${f.names.join(", ")})`;
            }
            if (i >= steps.length) return done({ minFree, at, fits, flips, height: H });
            window.scrollTo({ top: steps[i++]!, behavior: "instant" });
          }
          requestAnimationFrame(frame);
        };
        requestAnimationFrame(frame);
      }),
  );

/** The nav: its labels as drawn (a word split across lines is reported), its links' sizes, and the current page's link. */
const navFacts = (page: Page) =>
  page.evaluate(() => {
    const split: string[] = [];
    for (const l of document.querySelectorAll<HTMLElement>(".nav__label")) {
      const t = l.firstChild;
      if (!t || t.nodeType !== Node.TEXT_NODE || l.getBoundingClientRect().width <= 1) continue;
      const text = t.textContent ?? "";
      const tops: number[] = [];
      for (let k = 0; k < text.length; k++) {
        const r = document.createRange();
        r.setStart(t, k);
        r.setEnd(t, k + 1);
        tops.push(Math.round(r.getBoundingClientRect().top));
      }
      for (let k = 1; k < text.length; k++) if (text[k] !== " " && text[k - 1] !== " " && tops[k] !== tops[k - 1]) split.push(`${text} between "${text[k - 1]}" and "${text[k]}"`);
    }
    const fit = document.querySelector(".shell")!.getAttribute("data-fit");
    // Tight, on a phone: the nav shows glyphs only, its labels stay the links' names.
    const shownInTight =
      fit === "tight" && document.documentElement.clientWidth < 768 ? [...document.querySelectorAll<HTMLElement>(".nav__label")].filter((l) => l.getBoundingClientRect().width > 1).map((l) => l.textContent) : [];
    const links = [...document.querySelectorAll<HTMLElement>(".nav__link")].map((a) => a.getBoundingClientRect());
    const cur = document.querySelector<HTMLElement>('.nav__link[aria-current="page"]');
    return {
      split,
      shownInTight,
      names: [...document.querySelectorAll<HTMLElement>(".nav__link")].map((a) => a.textContent),
      small: links.filter((r) => r.width < 44 || r.height < 44).map((r) => `${Math.round(r.width)}×${Math.round(r.height)}`),
      current: cur ? { name: cur.textContent, mark: getComputedStyle(cur).boxShadow } : null,
      fit,
      nav: document.querySelector(".shell")!.getAttribute("data-nav"),
    };
  });

/** The current page's link is drawn on screen: scrolled to the end, the point at its middle is inside it. */
const currentOnScreen = (page: Page) =>
  page.evaluate(() => {
    window.scrollTo({ top: document.documentElement.scrollHeight, behavior: "instant" });
    const cur = document.querySelector<HTMLElement>('.nav__link[aria-current="page"]')!;
    const r = cur.getBoundingClientRect();
    const hit = document.elementFromPoint(r.left + r.width / 2, r.top + r.height / 2);
    return hit !== null && cur.contains(hit) && r.top >= 0 && r.bottom <= document.documentElement.clientHeight;
  });

async function shot(page: Page, name: string) {
  if (!SHOTS) return;
  mkdirSync(SHOTS, { recursive: true });
  await page.evaluate(() => window.scrollTo({ top: 0, behavior: "instant" }));
  await page.screenshot({ path: join(SHOTS, `${name}-${test.info().project.name}.png`) });
}

for (const height of [700, 560]) {
  test(`at 320, 360 and 390 px by ${height} px with the root font at 100, 150 and 200 %: the bars leave ${MIN_FREE * 100} % of the height free, the nav's labels are whole, and the shell's fit holds while the page scrolls`, async ({ page }) => {
    test.setTimeout(600_000);
    const fleetShare = new Map<string, number>();
    for (const pg of pages()) {
      for (const width of [320, 360, 390]) {
        for (const pct of [100, 150, 200]) {
          const label = `${pg.name}, ${width}×${height}, font ${pct} %`;
          await load(page, pg.path, width, height, pct);
          await expect(pg.ready(page), `${label}: the page`).toBeVisible();
          if (width === 320 && pct === 200 && height === 700 && pg.name !== "repos") await shot(page, `${pg.name}-320px-200pct`);
          const side = await sideways(page);
          expect.soft(side.over, `${label}: wider than the screen by ${side.over} px: ${side.who}`).toBeLessThanOrEqual(0);
          const nav = await navFacts(page);
          expect.soft(nav.split, `${label}: nav labels split inside a word`).toEqual([]);
          expect.soft(nav.shownInTight, `${label}: labels shown in the tight nav`).toEqual([]);
          expect.soft(nav.names, `${label}: the links' names`).toEqual(["Fleet", "Memory", "Bus", "Rooms"]);
          expect.soft(nav.small, `${label}: nav links under 44 px`).toEqual([]);
          expect.soft(nav.current?.name, `${label}: the current page`).toBe(pg.current);
          expect.soft(nav.current?.mark, `${label}: the current page's mark`).not.toBe("none");
          const results = await new AxeBuilder({ page }).withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa"]).analyze();
          const bad = results.violations.filter((v) => v.impact === "serious" || v.impact === "critical");
          expect.soft(bad.map((v) => `${v.id}: ${v.nodes.map((n) => n.target.join(" ")).join(" | ")}`), `${label}: axe`).toEqual([]);
          if (pg.name === "room") await expect.soft(pg.ready(page), `${label}: the composer`).toBeInViewport();
          const s = await scan(page);
          console.log(`fit ${label}: ${nav.fit}/${nav.nav}, least free ${Math.round(s.minFree)} of ${s.height} px (${Math.round((100 * s.minFree) / s.height)} %) at ${s.at}`);
          expect.soft(s.flips, `${label}: the fit changed while scrolling: ${s.fits.join(" → ")}`).toBe(0);
          expect.soft(s.minFree / s.height, `${label}: least free share, at ${s.at}`).toBeGreaterThanOrEqual(MIN_FREE);
          const key = `${width}×${height}, ${pct}`;
          if (pg.name === "fleet") fleetShare.set(key, s.minFree / s.height);
          else expect.soft(s.minFree / s.height, `${label}: no less free than Fleet at the same size`).toBeGreaterThanOrEqual((fleetShare.get(key) ?? 0) - 0.01);
          expect.soft(await currentOnScreen(page), `${label}: the current page's link on screen at the end`).toBe(true);
        }
      }
    }
  });
}

test("in a wide font at 320 px and 200 %, where the header would end below the nav's top, the bars still leave 45 % free", async ({ page }) => {
  test.setTimeout(240_000);
  for (const pg of pages()) {
    const label = `${pg.name}, wide font, 320×700, font 200 %`;
    await load(page, pg.path, 320, 700, 200, true);
    await expect(pg.ready(page), `${label}: the page`).toBeVisible();
    if (pg.name !== "repos") await shot(page, `${pg.name}-320px-200pct-wide-font`);
    // What the roomy shell would draw: with the fit forced roomy for one read, the header's bottom and the nav's top.
    const roomy = await page.evaluate(() => {
      const shell = document.querySelector(".shell")!;
      const was = [shell.getAttribute("data-fit"), shell.getAttribute("data-nav")] as const;
      shell.setAttribute("data-fit", "roomy");
      shell.setAttribute("data-nav", "sticky");
      const head = document.querySelector(".shell__header")!.getBoundingClientRect().height;
      const nav = document.querySelector(".shell__nav")!.getBoundingClientRect().height;
      if (was[0] !== null) shell.setAttribute("data-fit", was[0]);
      if (was[1] !== null) shell.setAttribute("data-nav", was[1]);
      return { head, navTop: document.documentElement.clientHeight - nav };
    });
    console.log(`wide ${label}: roomy header ${Math.round(roomy.head)} px, nav top ${Math.round(roomy.navTop)} px`);
    expect(roomy.head, `${label}: the case is the CI runner's (the header ends below the nav's top)`).toBeGreaterThan(roomy.navTop);
    const s = await scan(page);
    console.log(`wide ${label}: least free ${Math.round(s.minFree)} of ${s.height} px at ${s.at}`);
    expect.soft(s.flips, `${label}: the fit changed while scrolling: ${s.fits.join(" → ")}`).toBe(0);
    expect.soft(s.minFree / s.height, `${label}: least free share, at ${s.at}`).toBeGreaterThanOrEqual(MIN_FREE);
    // Sideways: the shell's pages; a room's own controls in this font are Rooms' (reported, not fixed here).
    const side = await sideways(page);
    if (pg.name === "room") console.log(`wide ${label}: ${side.over} px wider than the screen: ${side.who}`);
    else expect.soft(side.over, `${label}: wider than the screen by ${side.over} px: ${side.who}`).toBeLessThanOrEqual(0);
    const nav = await navFacts(page);
    expect.soft(nav.split, `${label}: nav labels split inside a word`).toEqual([]);
    expect.soft(nav.shownInTight, `${label}: labels shown in the tight nav`).toEqual([]);
  }
});

test("a room at 100 % text is as on main: the shell roomy, the header and the nav stuck, the composer on the nav", async ({ page }) => {
  for (const [width, height] of [
    [360, 740],
    [390, 700],
  ] as const) {
    const label = `room, ${width}×${height}, font 100 %`;
    await load(page, `/rooms/${room}`, width, height, 100);
    await expect(page.getByRole("combobox", { name: "Message to the room" }), `${label}: the composer`).toBeInViewport();
    await shot(page, `room-100pct-${width}x${height}`);
    const m = await page.evaluate(() => {
      const shell = document.querySelector(".shell")!;
      const cs = (sel: string) => getComputedStyle(document.querySelector(sel)!);
      const label = document.querySelector(".nav__label");
      return { fit: shell.getAttribute("data-fit"), nav: shell.getAttribute("data-nav"), head: cs(".shell__header").position, bar: cs(".shell__nav").position, dock: cs(".dock").bottom, label: label ? getComputedStyle(label).position : "no label element" };
    });
    // On main the header and the nav stick, the labels show, and the composer sits 3.75rem (60 px) above the bottom.
    expect.soft(m, label).toEqual({ fit: "roomy", nav: "sticky", head: "sticky", bar: "sticky", dock: "60px", label: "static" });
  }
});

test("the same size gives the same fit on every load: Fleet and the repositories at 360 px and 150 %, ten loads each, and the live chip's word does not change the header's height", async ({ page }) => {
  test.setTimeout(300_000);
  const answers = new Set<string>();
  for (const pg of pages().filter((p) => p.name !== "room")) {
    for (let i = 0; i < 10; i++) {
      await load(page, pg.path, 360, 700, 150);
      // As early as the shell is there, and again once the live chip says Live.
      await page.locator(".shell").waitFor();
      const early = await page.evaluate(() => `${document.querySelector(".shell")!.getAttribute("data-fit")} ${document.querySelector(".shell__header")!.getBoundingClientRect().height}`);
      await expect(pg.ready(page)).toBeVisible();
      await expect(page.locator(".live-indicator .live-word__now")).toHaveText("Live");
      const late = await page.evaluate(() => `${document.querySelector(".shell")!.getAttribute("data-fit")} ${document.querySelector(".shell__header")!.getBoundingClientRect().height}`);
      expect.soft(late, `${pg.name}, load ${i + 1}: the fit and the header's height from the first read to Live`).toBe(early);
      answers.add(late.split(" ")[0]!);
    }
  }
  console.log(`same fit: ${[...answers].join(", ")}`);
  expect([...answers], "one answer for both pages in twenty loads").toHaveLength(1);
});

test("a pinch zoom changes the visual viewport only: the fit, measured on the layout viewport, does not change", async ({ page, browserName }) => {
  test.skip(browserName !== "chromium", "the page scale is set through the DevTools protocol, which Playwright's WebKit has not");
  await load(page, "/fleet", 390, 700, 100);
  await expect(pages()[0]!.ready(page)).toBeVisible();
  const before = await page.evaluate(() => document.querySelector(".shell")!.getAttribute("data-fit"));
  expect(before).toBe("roomy");
  const cdp = await page.context().newCDPSession(page);
  await cdp.send("Emulation.setPageScaleFactor", { pageScaleFactor: 4 });
  // The shell measures again (a resize, as a browser's own bars can cause), now with a visual viewport a quarter as high.
  const after = await page.evaluate(async () => {
    await new Promise((r) => requestAnimationFrame(r));
    window.dispatchEvent(new Event("resize"));
    await new Promise((r) => requestAnimationFrame(r));
    return { fit: document.querySelector(".shell")!.getAttribute("data-fit"), visual: window.visualViewport?.height ?? 0, layout: document.documentElement.clientHeight };
  });
  console.log(`pinch: visual ${Math.round(after.visual)} px, layout ${after.layout} px, fit ${after.fit}`);
  expect(after.visual, "the visual viewport is smaller").toBeLessThan(after.layout / 2);
  expect(after.fit, "the fit").toBe(before);
  await cdp.send("Emulation.setPageScaleFactor", { pageScaleFactor: 1 });
});

test("a height that moves to and fro across where the shell turns tight does not flip it back each time (it leaves tight only below 40 %)", async ({ page }) => {
  await load(page, "/fleet", 360, 900, 150);
  await expect(pages()[0]!.ready(page)).toBeVisible();
  const fit = () => page.evaluate(() => document.querySelector(".shell")!.getAttribute("data-fit"));
  // Down in 10 px steps to the first height that is tight.
  let h = 900;
  while ((await fit()) === "roomy" && h > 300) {
    h -= 10;
    await page.setViewportSize({ width: 360, height: h });
  }
  expect(await fit(), "tight at some height").toBe("tight");
  console.log(`tight from ${h} px`);
  // A browser's own bars come and go by about this much (a phone's address bar); to and fro six times.
  const seen: string[] = [];
  for (let i = 0; i < 6; i++) {
    await page.setViewportSize({ width: 360, height: h + 40 });
    seen.push(String(await fit()));
    await page.setViewportSize({ width: 360, height: h });
    seen.push(String(await fit()));
  }
  expect(seen, `the fit at ${h + 40} and ${h} px, six times`).toEqual(Array(12).fill("tight"));
});

test("at 100 % text the header keeps its rows: the live chip's reserved width at 320, 360, 390, 768 and 1280 px", async ({ page }) => {
  for (const width of [320, 360, 390, 768, 1280]) {
    await load(page, "/fleet", width, 800, 100);
    await expect(pages()[0]!.ready(page)).toBeVisible();
    await expect(page.locator(".live-indicator")).toContainText("Live");
    const head = await page.evaluate(() => document.querySelector(".shell__header")!.getBoundingClientRect().height);
    console.log(`header ${width} px at 100 %: ${Math.round(head)} px`);
    if (width <= 390) await shot(page, `header-100pct-${width}px`);
    const side = await sideways(page);
    expect(side.over, `${width} px: wider than the screen by ${side.over} px: ${side.who}`).toBeLessThanOrEqual(0);
  }
});
