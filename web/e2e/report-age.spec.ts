// The Fleet board says how old each machine's report is ("reported 12 min ago"),
// computed in the browser from the timestamp the server already sent and moved
// on by a local timer: no request, no polling. The browser's clock is Playwright's.
import AxeBuilder from "@axe-core/playwright";
import { expect, test } from "@playwright/test";
import { watchCsp } from "./harness";
import { setFixtureNow } from "../tests/fixtures";
import { check, doctor, makeNode, minutes, mockApi } from "./mock";

// mock.ts pins the fixture clock when the worker loads it; these tests state exact ages, so pin it again for each.
test.beforeEach(() => setFixtureNow(Date.now()));

const fleet = () => [makeNode("age-a", { label: "age-host", receivedAgoMs: minutes(12), doctor: doctor([check("kit.version", "pass", "live")], minutes(12)) })];

test("the age beside the state moves with the clock and asks the server for nothing", async ({ page }) => {
  const csp = await watchCsp(page);
  await mockApi(page, { nodes: [makeNode("age-a", { label: "age-host", receivedAgoMs: 100_000, doctor: doctor([check("kit.version", "pass", "live")], 100_000) })], stream: "live" });
  await page.clock.install(); // the page's timers are Playwright's from here: time is moved by hand below
  await page.goto("/fleet");
  const table = page.getByRole("table", { name: /Machines/ });
  const age = table.locator("time", { hasText: /^reported / });
  await expect(age).toHaveText("reported 1 min ago");
  await expect(table.getByText("Healthy")).toBeVisible();
  expect(await age.getAttribute("datetime")).toMatch(/^\d{4}-\d\d-\d\dT/); // the exact timestamp stays available
  expect(await age.getAttribute("title")).toBeTruthy();

  const requests: string[] = [];
  page.on("request", (r) => {
    if (new URL(r.url()).pathname.startsWith("/v1/")) requests.push(r.url());
  });
  // 40 s: one tick of the shared 30 s clock, inside the stream's 50 s silence rule, so the app's own fallback refresh cannot fire.
  await page.clock.runFor(40_000);
  await expect(age).toHaveText("reported 2 min ago");
  expect(requests).toEqual([]);

  // Much later: the age keeps moving (the fallback refresh may fetch by then; the text does not depend on it).
  await page.clock.runFor(minutes(10));
  await expect(age).toHaveText("reported 12 min ago");

  // The age is never announced: it is not inside the polite live region, and nothing the region said mentions it
  // (the region does announce the stream's own state changes, which are not the age).
  expect(await age.evaluate((el) => el.closest("[aria-live], [role='status'], [role='alert']") === null)).toBe(true);
  await expect(page.getByTestId("live-region")).not.toContainText(/reported|\bago\b/);

  const results = await new AxeBuilder({ page }).withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "best-practice"]).analyze();
  expect(results.violations.filter((v) => v.impact === "serious" || v.impact === "critical").map((v) => v.id)).toEqual([]);
  expect(await csp.violations()).toEqual([]);
});

test("past the stale threshold the row turns STALE and keeps its age, with no report line beside it", async ({ page }) => {
  await mockApi(page, { nodes: fleet(), stream: "live" });
  await page.clock.install();
  await page.goto("/fleet");
  const table = page.getByRole("table", { name: /Machines/ });
  await expect(table.getByText("Healthy")).toBeVisible();
  await page.clock.runFor(minutes(110)); // 12 min + 110 min = 122 min: past twice the push interval
  await expect(table.getByText(/STALE — data 2\s?hr old/)).toBeVisible();
  await expect(table.getByText("Healthy")).toHaveCount(0);
  await expect(table.locator("tr.row--stale")).toHaveCount(1);
});

test("the machine page shows the same age beside the state", async ({ page }) => {
  await mockApi(page, { nodes: fleet(), stream: "live" });
  await page.goto("/fleet/machines/cockpit-fixture-age-a");
  await expect(page.getByRole("heading", { level: 1, name: "age-host" })).toBeVisible();
  await expect(page.locator("dl.facts").getByText("reported 12 min ago")).toBeVisible();
});
