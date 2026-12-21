// The CSP is not negotiable (AGENTS.md "Notes for the UI lane"): the app must
// load and render against the real server with the policy as it stands, and the
// browser console must show zero violations.
import { expect, test } from "@playwright/test";
import { watchCsp } from "./harness";
import { ContractVersion } from "../src/generated/cockpitapi";
import { makeEntry, makeHit, makeMessage, mockApi, signedOut } from "./mock";

const POLICY = "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; font-src 'self'; connect-src 'self'; worker-src 'self'; manifest-src 'self'; object-src 'none'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'";

test("the real server sends the strict policy with the app page", async ({ request }) => {
  const res = await request.get("/");
  expect(res.status()).toBe(200);
  expect(res.headers()["content-security-policy"]).toBe(POLICY);
  expect(res.headers()["cache-control"]).toBe("no-cache");
  expect(await res.text()).toContain('id="root"'); // the app, not the page that says this build has no UI
});

test("caching: /assets/* is immutable, index.html and theme-init.js revalidate, and a missing asset is a 404", async ({ request }) => {
  const html = await (await request.get("/")).text();
  const assets = [...html.matchAll(/(?:src|href)="(\/assets\/[^"]+)"/g)].map((m) => m[1]!);
  expect(assets.length).toBeGreaterThanOrEqual(2);
  for (const a of assets) {
    const r = await request.get(a);
    expect(r.headers()["cache-control"], a).toBe("public, max-age=31536000, immutable");
    expect(r.headers()["etag"], a).toBeTruthy();
  }
  for (const p of ["/", "/theme-init.js", "/fleet"]) {
    const r = await request.get(p);
    expect(r.headers()["cache-control"], p).toBe("no-cache");
    expect(r.headers()["etag"], p).toBeTruthy();
  }
  const missing = await request.get("/assets/index-doesnotexist.js");
  expect(missing.status()).toBe(404);
  expect(missing.headers()["cache-control"] ?? "").not.toContain("immutable");
  expect(await missing.text()).not.toContain('id="root"');
});

test("not signed in, against the real server and the real /v1/meta: renders sign-in, mode badge from meta, zero CSP violations", async ({ page, baseURL }) => {
  const csp = await watchCsp(page);
  const meta = page.waitForResponse((r) => new URL(r.url()).pathname === "/v1/meta");
  await page.goto("/");
  const body = await (await meta).json();
  expect(body).toEqual({ contract_version: ContractVersion, mode: "fleet" }); // the short form: no server_version
  await expect(page.getByRole("heading", { name: "Sign in" })).toBeVisible();
  await expect(page.getByTestId("mode-badge")).toHaveText(`Fleet · ${new URL(baseURL!).host}`);
  await expect(page).toHaveTitle(/Fleet/);
  await expect(page.getByRole("navigation")).toHaveCount(0);
  // The page is styled by the external stylesheet alone: a real, non-default background.
  const bg = await page.evaluate(() => getComputedStyle(document.body.parentElement!).backgroundColor);
  expect(bg).not.toBe("rgba(0, 0, 0, 0)");
  expect(await csp.violations()).toEqual([]);
  expect(csp.consoleErrors).toEqual([]);
});

test("the sign-in form posts to /v1/session only, as JSON, and a wrong secret is reported against the field", async ({ page }) => {
  const csp = await watchCsp(page);
  const seen: string[] = [];
  page.on("request", (r) => r.method() !== "GET" && seen.push(`${r.method()} ${new URL(r.url()).pathname} ${r.headers()["content-type"] ?? ""}`));
  await page.goto("/");
  await page.getByLabel("Login secret").fill("an-incorrect-secret-typed-in-a-test");
  const answered = page.waitForResponse((r) => r.request().method() === "POST");
  await page.getByRole("button", { name: "Continue" }).click();
  expect((await answered).status()).toBe(401); // the real server rejects a wrong secret
  await expect(page.getByRole("alert")).toContainText("The login secret was not accepted.");
  await expect(page.getByLabel("Login secret")).toBeFocused();
  await expect(page.getByLabel("Login secret")).toHaveValue("");
  expect(seen).toEqual(["POST /v1/session application/json"]);
  expect(page.url()).not.toContain("incorrect");
  expect(await csp.violations()).toEqual([]);
});

test("NEGATIVE CONTROL: the harness does catch an inline style, an inline script and a third-party fetch", async ({ page }) => {
  const csp = await watchCsp(page);
  await page.goto("/");
  await expect(page.getByRole("heading", { name: "Sign in" })).toBeVisible();
  await page.evaluate(() => {
    const s = document.createElement("style");
    s.textContent = "body{outline:3px solid red}";
    document.head.appendChild(s);
    const sc = document.createElement("script");
    sc.textContent = "window.__ran = true";
    document.head.appendChild(sc);
    const d = document.createElement("div");
    d.setAttribute("style", "color:red");
    document.body.appendChild(d);
  });
  await page.evaluate(() => fetch("https://example.invalid/x").catch(() => undefined));
  const v = await csp.violations();
  expect(v.some((x) => x.startsWith("style-src"))).toBe(true);
  expect(v.some((x) => x.startsWith("script-src"))).toBe(true);
  expect(v.some((x) => x.startsWith("connect-src"))).toBe(true);
  expect(await page.evaluate(() => (window as unknown as { __ran?: boolean }).__ran)).toBeUndefined();
});

test("a deep link with a dotted machine id is served the app by the real server and renders under the CSP", async ({ page }) => {
  const csp = await watchCsp(page);
  await mockApi(page, { stream: "down" });
  const res = await page.goto("/fleet/machines/host.example.01");
  expect(res?.status()).toBe(200);
  await expect(page.getByRole("heading", { name: "Unknown machine" })).toBeVisible();
  expect(await csp.violations()).toEqual([]);
});

test("/v1/ is never answered by the app, and a missing asset is a 404, not index.html", async ({ request }) => {
  const api = await request.get("/v1/does-not-exist");
  expect(api.status()).toBe(404);
  expect(api.headers()["content-type"]).toContain("application/json");
  expect((await request.get("/assets/missing.js")).status()).toBe(404);
});

test("the signed-in app, with every Fleet state mocked, runs under the real CSP with zero violations", async ({ page }) => {
  const csp = await watchCsp(page);
  for (const [path, scenario] of [
    ["/fleet", { stream: "live" as const }],
    ["/fleet", { stream: "down" as const }],
    ["/fleet", { nodes: "error" as const, stream: "down" as const }],
    ["/fleet", { nodes: "empty" as const, stream: "live" as const }],
    ["/fleet/repos", { stream: "live" as const }],
    ["/fleet/machines/cockpit-fixture-build-01", { stream: "live" as const }],
    ["/memory", { stream: "live" as const }],
    ["/memory?q=tier", { memory: { hits: [makeHit("a", { title: "<img src=x onerror=alert(1)> hostile" })] }, stream: "live" as const }],
    ["/memory/cockpit-fixture-mem-a", { memory: { entry: makeEntry("a", { body: "<script>alert(1)</script> https://docs.example.com/x" }) }, stream: "live" as const }],
    ["/bus", { bus: { messages: [makeMessage("a", { subject: "<img src=x onerror=alert(1)>" })] }, stream: "live" as const }],
    ["/bus/cockpit-fixture-msg-a", { bus: { message: makeMessage("a", { kind: "alert", body: "<script>alert(1)</script>" }) }, stream: "live" as const }],
  ] as const) {
    await page.unrouteAll();
    await mockApi(page, scenario);
    await page.goto(path);
    await expect(page.locator("main h1")).toBeVisible();
    await page.waitForTimeout(250);
  }
  expect(await csp.violations()).toEqual([]);
  expect(csp.consoleErrors.filter((e) => !/Failed to load resource/.test(e))).toEqual([]); // the mocked 502 is a network error line, not a violation
});

test("signed out (mocked short meta) the sign-in page is the only thing rendered", async ({ page }) => {
  await mockApi(page, signedOut);
  await page.goto("/fleet/machines/cockpit-fixture-build-01");
  await expect(page.getByRole("heading", { name: "Sign in" })).toBeVisible();
  expect(page.url()).toContain("/fleet/machines/cockpit-fixture-build-01"); // the place is kept for after sign-in
});
