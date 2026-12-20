// The shell on a long page, in a real browser: scrolled to the end, the brand and the navigation are still in view and
// nothing paints over them, and nothing of the page shows between the sticky header and a sticky bar under it. A
// regression guard for the navigation that scrolled away with the page while still painting over the header (a static
// grid item keeps its z-index) and for the three different numbers that stood for the header's height.
import { expect, test, type Page } from "@playwright/test";
import { mkdirSync } from "node:fs";
import { join } from "node:path";
import { FakeRooms, exampleRooms } from "../tests/fakeRooms";
import { FIXTURE_MARKER, makeMessage } from "../tests/fixtures";
import { mockMemoryAndBus } from "./mock";
import { mockRooms } from "./roomsMock";

const SHOTS = process.env.COCKPIT_SCREENSHOT_DIR;
if (SHOTS) mkdirSync(SHOTS, { recursive: true });
const DOCS = `${FIXTURE_MARKER}-docs-sweep`;
const SIZES = { desktop: { width: 1440, height: 900 }, tablet: { width: 1000, height: 800 }, phone: { width: 360, height: 740 } } as const;

/** What is at the middle of each element, and whether it is the element (or inside it). */
async function covered(page: Page, selector: string) {
  return page.evaluate((sel) => {
    const out: string[] = [];
    for (const el of Array.from(document.querySelectorAll<HTMLElement>(sel))) {
      const r = el.getBoundingClientRect();
      const x = r.left + r.width / 2;
      const y = r.top + r.height / 2;
      if (r.width === 0 || r.height === 0) {
        out.push(`${el.textContent?.trim()}: has no box`);
        continue;
      }
      if (y < 0 || y > innerHeight || x < 0 || x > innerWidth) {
        out.push(`${el.textContent?.trim()}: outside the viewport (${Math.round(x)}, ${Math.round(y)})`);
        continue;
      }
      const top = document.elementFromPoint(x, y);
      if (!top || !(el === top || el.contains(top) || top.contains(el))) out.push(`${el.textContent?.trim()}: covered by ${top?.tagName}.${top?.className}`);
    }
    return out;
  }, selector);
}

async function expectShellInView(page: Page, where: string) {
  expect(await covered(page, ".shell__header .brand"), `${where}: the brand`).toEqual([]);
  expect(await covered(page, ".shell__nav .nav__link"), `${where}: the navigation links`).toEqual([]);
}

async function scrollEnd(page: Page, fraction = 1) {
  await page.evaluate((f) => window.scrollTo(0, (document.documentElement.scrollHeight - innerHeight) * f), fraction);
  await page.waitForTimeout(150);
}

for (const size of ["desktop", "tablet", "phone"] as const) {
  test(`a long room, ${size}: the brand and the navigation stay in view and uncovered; nothing shows between the header and the room's bar`, async ({ page }) => {
    await page.setViewportSize(SIZES[size]);
    const fake: FakeRooms = exampleRooms();
    fake.bulk(DOCS, 300);
    await mockRooms(page, fake);
    await page.goto(`/rooms/${DOCS}`);
    await page.getByRole("list", { name: "Messages, oldest first" }).waitFor();
    for (const f of [0, 0.3, 0.7, 1]) {
      await scrollEnd(page, f);
      await expectShellInView(page, `${size} at ${f}`);
      if (SHOTS && f === 0.3) {
        for (const scheme of ["light", "dark"] as const) {
          await page.emulateMedia({ colorScheme: scheme });
          await page.screenshot({ path: join(SHOTS, `room-scrolled.${size}.${scheme}.png`) });
        }
        await page.emulateMedia({ colorScheme: "light" });
      }
      // A sticky column (the room list, the seats) never rides up under the header, not even at the end of the page.
      if (size !== "phone") {
        const rides = await page.evaluate(() => {
          const head = document.querySelector<HTMLElement>(".shell__header")!.getBoundingClientRect().bottom;
          return Array.from(document.querySelectorAll<HTMLElement>(".rooms__list, .rooms__seats")).filter((el) => el.offsetParent !== null && el.getBoundingClientRect().top < head - 0.5).map((el) => `${el.className} starts ${Math.round(el.getBoundingClientRect().top)}, the header ends ${Math.round(head)}`);
        });
        expect(rides, `${size} at ${f}: sticky columns under the header`).toEqual([]);
      }
      if (f === 0) continue; // at the top the bar sits in the page's flow, not against the header
      const gap = await page.evaluate(() => {
        const head = document.querySelector<HTMLElement>(".shell__header")!.getBoundingClientRect();
        const wide = innerWidth > 900;
        const sticky = (wide ? document.querySelector<HTMLElement>(".room__bar") : document.querySelector<HTMLElement>(".room__title"))!;
        const r = sticky.getBoundingClientRect();
        // Sample a line just under the header, across the page body's width: all of it must be the sticky bar (or its box).
        const hits = new Set<string>();
        const left = Math.max(r.left + 4, 0);
        for (let x = left; x < Math.min(r.right - 4, innerWidth); x += 24) {
          const y = head.bottom + 1;
          const top = document.elementFromPoint(x, y);
          hits.add(top && sticky.contains(top) ? "bar" : `${top?.tagName}.${top?.className}`);
        }
        return { barTop: r.top, headBottom: head.bottom, hits: Array.from(hits) };
      });
      expect(Math.abs(gap.barTop - gap.headBottom), `${size} at ${f}: the bar starts where the header ends`).toBeLessThanOrEqual(1);
      expect(gap.hits, `${size} at ${f}: what is just under the header`).toEqual(["bar"]);
    }
  });
}

for (const size of ["desktop", "tablet", "phone"] as const) {
  test(`another long page (the bus), ${size}: the brand and the navigation stay in view and uncovered`, async ({ page }) => {
    await page.setViewportSize(SIZES[size]);
    await mockRooms(page, exampleRooms());
    await mockMemoryAndBus(page, { bus: { messages: Array.from({ length: 160 }, (_, i) => makeMessage(`long-${i}`, { subject: `Message number ${i}` })) } });
    await page.goto("/bus");
    await page.getByTestId("bus-summary").waitFor();
    for (const f of [0.5, 1]) {
      await scrollEnd(page, f);
      expect(await page.evaluate(() => document.documentElement.scrollHeight > innerHeight * 2)).toBe(true);
      await expectShellInView(page, `bus ${size} at ${f}`);
    }
  });
}

test("the header's height is one property: the shell sets it from what is drawn and the sticky offsets use it", async ({ page }) => {
  await page.setViewportSize(SIZES.desktop);
  await mockRooms(page, exampleRooms());
  await page.goto("/rooms");
  await page.getByRole("heading", { level: 1, name: "Rooms" }).waitFor();
  const { measured, drawn, nav } = await page.evaluate(() => ({
    measured: parseFloat(getComputedStyle(document.documentElement).getPropertyValue("--shell-head")),
    drawn: document.querySelector<HTMLElement>(".shell__header")!.getBoundingClientRect().height,
    nav: parseFloat(getComputedStyle(document.querySelector(".shell__nav ul")!).top),
  }));
  expect(Math.abs(measured - drawn)).toBeLessThanOrEqual(1);
  expect(Math.abs(nav - drawn)).toBeLessThanOrEqual(1);
});
