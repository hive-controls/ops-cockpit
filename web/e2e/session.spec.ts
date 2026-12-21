// Sign-in, reload, stream state and sign-out against the REAL ops-cockpit
// binary, started with a login secret generated at run time (see
// playwright.config.ts for the three servers and why). Nothing here is mocked:
// the answers are whatever the server's session routes produce.
import { DatabaseSync } from "node:sqlite";
import { join } from "node:path";
import { expect, test, type Page } from "@playwright/test";
import { CapabilityFleetNodes, CapabilityStreamTyped, ContractVersion, StreamPingInterval, type Meta } from "../src/generated/cockpitapi";
import { origin, serverAt, tls, watchCsp } from "./harness";

const SECRET = process.env.COCKPIT_E2E_LOGIN_SECRET!;
// Plain-HTTP loopback names the cookie with the port; https (the WebKit project) uses the __Host- name.
const COOKIE = (offset: number) => (tls() ? "__Host-ops-cockpit-session" : `ops-cockpit-session-${new URL(origin(offset)).port}`);

const signInPage = (p: Page) => p.getByRole("heading", { level: 1, name: "Sign in" });
async function signIn(page: Page, secret: string) {
  await page.getByLabel("Login secret").fill(secret);
  await page.getByRole("button", { name: "Continue" }).click();
}
const metaOf = async (page: Page): Promise<Meta> => (await page.request.get("/v1/meta")).json();

test.describe("the server has a login secret", () => {
  test("sign in through the form, land in the app, reload, stream state, sign out, and the short meta returns", async ({ page, context }) => {
    test.setTimeout(StreamPingInterval * 4);
    const csp = await watchCsp(page);
    const posts: string[] = [];
    page.on("request", (r) => r.method() !== "GET" && posts.push(`${r.method()} ${new URL(r.url()).pathname}`));

    // A deep link while signed out: the sign-in page, with the place kept.
    await page.goto("/fleet");
    await expect(signInPage(page)).toBeVisible();
    expect(await metaOf(page)).toEqual({ contract_version: ContractVersion, mode: "fleet" }); // short form

    // Sign in: 204 and a cookie that script can never read.
    const answered = page.waitForResponse((r) => r.request().method() === "POST" && new URL(r.url()).pathname === "/v1/session");
    await signIn(page, SECRET);
    const res = await answered;
    expect(res.status()).toBe(204);
    expect(res.request().postDataJSON()).toEqual({ login_secret: SECRET });
    await expect(signInPage(page)).toHaveCount(0);
    expect(new URL(page.url()).pathname).toBe("/fleet");
    const cookies = (await context.cookies()).filter((c) => c.name === COOKIE(0));
    expect(cookies, "the browser kept the session cookie").toHaveLength(1);
    expect(cookies[0]).toMatchObject({ httpOnly: true, sameSite: "Strict", path: "/" });
    expect(await page.evaluate(() => document.cookie)).toBe("");
    expect(page.url()).not.toContain(SECRET);

    // What the server offers decides what the Fleet page is: the empty first-run
    // state when it serves the inventory, "Not offered" when it does not.
    const meta = await metaOf(page);
    expect(meta.server_version).toBeTruthy();
    const offered = meta.capabilities ?? [];
    test.info().annotations.push({ type: "capabilities", description: JSON.stringify(offered) });
    await expect(page.getByRole("heading", { level: 1, name: "Fleet" })).toBeVisible();
    if (offered.includes(CapabilityFleetNodes)) await expect(page.getByText("No machines have reported yet.")).toBeVisible();
    else await expect(page.getByText("Not offered by this server.")).toBeVisible();

    // A reload keeps the session: the cookie is the credential, nothing is in storage.
    await page.reload();
    await expect(page.getByRole("heading", { level: 1, name: "Fleet" })).toBeVisible();
    await expect(signInPage(page)).toHaveCount(0);
    expect((await metaOf(page)).server_version).toBe(meta.server_version);
    expect(await page.evaluate(() => JSON.stringify([Object.entries(window.localStorage), Object.entries(window.sessionStorage)]))).not.toContain(SECRET);

    // The event stream: live when the server serves one, the documented state otherwise.
    const indicator = page.locator(".live-indicator");
    const word = indicator.locator(".live-word__now"); // the word shown, not the spares that reserve its width
    if (offered.includes(CapabilityStreamTyped)) {
      // UI spec 1.4: an open connection alone is not Live. A browser dispatches nothing for the
      // id-only cursor frame, but the server sends a ping at once after it, so Live follows
      // within seconds, too fast to assert Connecting here (the UI itself tolerates Connecting for up to
      // twice StreamPingInterval; the unit tests in src/live cover that rule).
      await expect(word).toHaveText("Live", { timeout: 5_000 });
    } else {
      await expect(word).toHaveText("Paused");
      await indicator.click();
      await expect(page.getByRole("group", { name: "Live updates" })).toContainText("This server does not offer live updates");
      await page.keyboard.press("Escape");
    }

    // Sign out: DELETE answers 204, the cookie is gone, the sign-in page returns.
    await page.getByRole("button", { name: "Account menu" }).click();
    const out = page.waitForResponse((r) => r.request().method() === "DELETE" && new URL(r.url()).pathname === "/v1/session");
    await page.getByRole("button", { name: "Sign out" }).click();
    expect((await out).status()).toBe(204);
    await expect(signInPage(page)).toBeVisible();
    expect((await context.cookies()).filter((c) => c.name === COOKIE(0))).toHaveLength(0);
    expect(await metaOf(page)).toEqual({ contract_version: ContractVersion, mode: "fleet" });
    expect(posts).toEqual(["POST /v1/session", "DELETE /v1/session"]);
    expect(await csp.violations()).toEqual([]);
    expect(csp.consoleErrors).toEqual([]);
  });

  test("without its cookie a browser is signed out: the session lives in the cookie alone", async ({ page, context }) => {
    await page.goto("/fleet");
    await signIn(page, SECRET);
    await expect(page.getByRole("heading", { level: 1, name: "Fleet" })).toBeVisible();
    // The cookie is the whole credential: dropping it signs the browser out.
    await context.clearCookies();
    await page.reload();
    await expect(signInPage(page)).toBeVisible();
  });

  test("a page opened at another loopback name is refused at sign-in with the address message, and nothing is signed in", async ({ page }) => {
    // The server's public origin is http(s)://127.0.0.1:PORT; localhost has the same Host rule but another Origin.
    await page.goto(origin(0).replace("127.0.0.1", "localhost") + "/");
    await expect(signInPage(page)).toBeVisible();
    await signIn(page, SECRET);
    await expect(page.getByRole("alert")).toContainText("does not match the server's configured address");
    await expect(page.getByLabel("Login secret")).toBeFocused();
  });

  test("the loopback Host guard: a Host that is not a loopback name with the listen port is refused with the error body", async ({ request }) => {
    const res = await request.get("/v1/meta", { headers: { Host: "cockpit.example.com" } });
    expect(res.status()).toBe(403);
    const body = await res.json();
    expect(typeof body.error).toBe("string");
    expect(JSON.stringify(body)).not.toContain(SECRET);
  });
});

test.describe("the server has no login secret", () => {
  test.use(serverAt(1));
  test("sign-in says it is not set up and what the operator does, instead of a generic failure", async ({ page }) => {
    await page.goto("/");
    await expect(signInPage(page)).toBeVisible();
    await signIn(page, "any-secret-typed-in-a-test");
    const alert = page.getByRole("alert");
    await expect(alert).toContainText("Sign-in is not set up on this server");
    await expect(alert).toContainText("OPS_COCKPIT_LOGIN_SECRET");
    await expect(alert).not.toContainText("Sign-in failed");
    await expect(alert).not.toContainText("Try again in");
    await expect(page.getByRole("button", { name: "Continue" })).toBeEnabled();
    expect(await (await page.request.get("/v1/meta")).json()).toEqual({ contract_version: ContractVersion, mode: "fleet" });
  });
});

test.describe("limits and a busy database", () => {
  test.use(serverAt(2));
  test.describe.configure({ mode: "serial" });

  test("503: with the database's write lock held elsewhere, sign-in says try again (not a wrong secret) and works once the lock is released", async ({ page, context }) => {
    test.setTimeout(60_000);
    const lock = new DatabaseSync(join(`${process.env.COCKPIT_E2E_LIMITED_DATA!}${tls() ? "-tls" : ""}`, "ops-cockpit.db"));
    lock.exec("PRAGMA busy_timeout = 1000");
    lock.exec("BEGIN IMMEDIATE");
    try {
      await page.goto("/");
      const answered = page.waitForResponse((r) => r.request().method() === "POST" && new URL(r.url()).pathname === "/v1/session", { timeout: 20_000 });
      await signIn(page, SECRET);
      const res = await answered;
      expect(res.status()).toBe(503);
      expect(Number(res.headers()["retry-after"])).toBeGreaterThan(0);
      const alert = page.getByRole("alert");
      await expect(alert).toContainText("The server is busy");
      await expect(alert).not.toContainText("not accepted");
      await expect(alert).not.toContainText("Sign-in failed");
    } finally {
      lock.exec("ROLLBACK");
      lock.close();
    }
    // The wait from Retry-After is honoured, then the same secret succeeds.
    await expect(page.getByRole("button", { name: "Continue" })).toBeEnabled({ timeout: 20_000 });
    await signIn(page, SECRET);
    await expect(signInPage(page)).toHaveCount(0);
    expect((await context.cookies()).filter((c) => c.name === COOKIE(2))).toHaveLength(1);
  });

  test("429: past five attempts a minute the form shows the wait from Retry-After and holds the button", async ({ page, request }) => {
    let wait = 0;
    for (let i = 0; i < 10 && !wait; i++) {
      const r = await request.post("/v1/session", { data: { login_secret: "wrong-secret-typed-in-a-test" } });
      if (r.status() === 429) wait = Number(r.headers()["retry-after"]);
      else expect(r.status()).toBe(401);
    }
    expect(wait, "the server answered 429 with a positive Retry-After").toBeGreaterThan(0);
    await page.goto("/");
    await signIn(page, "another-wrong-secret-typed-in-a-test");
    const alert = page.getByRole("alert");
    await expect(alert).toContainText("Too many sign-in attempts.");
    const shown = Number((await alert.textContent())!.match(/Try again in (\d+) s/)?.[1]);
    expect(shown).toBeGreaterThan(0);
    expect(shown).toBeLessThanOrEqual(wait);
    await expect(page.getByRole("button", { name: "Continue" })).toBeDisabled();
  });
});
