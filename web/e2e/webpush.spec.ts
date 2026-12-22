// Web push in the browser against the real server, started with --approvals --web-push (design section 11). No test
// ever reaches a real push service: the browser's own pushManager.subscribe is replaced before any page script runs,
// either by a spy that refuses (Chromium's real worker) or by a double whose endpoint is on .invalid, a name that never
// resolves, so the server's test push fails as "could not be reached".
//
// Chromium reaches its server at http://localhost (a secure context), registers the real /sw.js and, through the
// DevTools protocol (ServiceWorker.deliverPushMessage), delivers pushes to it: the notification it shows is read back
// by asking the worker (its list message), never by a read of the page's own: a read that overlaps a show still in
// progress can lose the new notification in Chromium, so every show, read and close goes through the worker's one
// queue. Playwright's WebKit has no DevTools protocol and runs the page with the double only; there
// it also shows the iPhone's Home Screen steps when Safari offers no PushManager.
import AxeBuilder from "@axe-core/playwright";
import { createECDH, randomBytes } from "node:crypto";
import { expect, request as playwrightRequest, test, type APIRequestContext, type BrowserContext, type BrowserType, type Page } from "@playwright/test";
import { origin, tls, watchCsp } from "./harness";
import { call, startReal, type Real } from "./realServer";
import { SCENARIO_MACHINE } from "../tests/roomsScenario";
import { CLOSE_STALE_MESSAGE, LIST_MESSAGE } from "../src/sw/logic";

// Not one of the config's servers: this file owns ports 16 and 17 (harness.ts origin).
const PORT = 16;
test.describe.configure({ mode: "serial" });

const base = (offset = 0) => (tls() ? origin(PORT + offset) : origin(PORT + offset).replace("127.0.0.1", "localhost"));
const listen = (offset = 0) => (tls() ? undefined : `127.0.0.1:${new URL(base(offset)).port}`);
// eslint-disable-next-line no-empty-pattern -- Playwright reads the fixtures a function needs from this pattern
test.use({ baseURL: async ({}, provide: (url: string) => Promise<void>) => provide(base()) });

let real: Real;
let person: APIRequestContext;

test.beforeAll(async () => {
  test.setTimeout(240_000);
  // An http loopback origin is not a contact a push service accepts: name one (owner decision W2).
  const flags = ["--approvals", "--web-push", "--web-push-contact", "mailto:ops@example.com", ...(tls() ? [] : ["--public-origin", base()])];
  real = await startReal(base(), { flags, listen: listen() });
  person = await playwrightRequest.newContext({ baseURL: base(), ignoreHTTPSErrors: true, storageState: { cookies: real.cookies, origins: [] }, extraHTTPHeaders: { Origin: base() } });
});
test.afterAll(async () => {
  await person?.dispose();
  await real?.stop();
});

const devices = async () => (await call(person, "POST", "/v1/web-push/devices", {})).json.devices as { id: string; host: string; state: string; last_failure: string }[];
const clearDevices = async () => {
  for (const d of await devices()) await person.delete(`/v1/web-push/subscription/${d.id}`);
};

async function signedIn(page: Page, path: string, cookies = real.cookies) {
  await page.context().addCookies(cookies);
  await page.goto(path);
}
/** A session of its own (signing it out leaves the test's own session, which reads the device list, signed in). */
async function ownSession() {
  const ctx = await playwrightRequest.newContext({ baseURL: base(), ignoreHTTPSErrors: true, extraHTTPHeaders: { Origin: base() } });
  expect((await ctx.post("/v1/session", { data: { login_secret: real.loginSecret } })).status()).toBe(204);
  const cookies = (await ctx.storageState()).cookies;
  await ctx.dispose();
  return cookies;
}
const stateLine = (page: Page) => page.locator("[data-push-state]");
const panel = (page: Page) => page.getByRole("region", { name: "Notifications" });

/**
 * Before any page script: every call that could prompt or subscribe is recorded, and the browser's own subscribe never
 * runs (it would contact the browser maker's push service).
 */
async function spyPrompts(context: BrowserContext) {
  await context.addInitScript(() => {
    const w = window as unknown as { __prompts: string[] };
    w.__prompts = [];
    if (typeof Notification !== "undefined") {
      // Headless Chromium answers Notification.permission "denied" even when navigator.permissions says the permission
      // is granted or not asked yet; a browser a person uses answers "default" until asked. The page reads it as a
      // browser a person uses would answer.
      Object.defineProperty(Notification, "permission", { configurable: true, get: () => "default" });
      const orig = Notification.requestPermission.bind(Notification);
      Notification.requestPermission = (...a: Parameters<typeof Notification.requestPermission>) => {
        w.__prompts.push("requestPermission");
        return orig(...a);
      };
    }
    if (typeof PushManager !== "undefined") {
      PushManager.prototype.subscribe = function () {
        w.__prompts.push("subscribe");
        return Promise.reject(new DOMException("this test never subscribes for real", "NotAllowedError"));
      };
    }
  });
}

/**
 * The browser's push parts replaced by a double (as tests/fakePush.ts does in the unit tests): a subscription whose
 * endpoint is on .invalid and whose keys are a real P-256 point and a 16-octet secret, so the server stores it and
 * tries to send to it. `noPush` removes PushManager and Notification instead (Safari outside a Home Screen app).
 */
async function pushDouble(context: BrowserContext, mode: "double" | "noPush" = "double") {
  const ecdh = createECDH("prime256v1");
  ecdh.generateKeys();
  const keys = { p256dh: [...ecdh.getPublicKey()], auth: [...randomBytes(16)], tag: randomBytes(6).toString("hex"), mode };
  await context.addInitScript((k) => {
    const w = window as unknown as Record<string, unknown>;
    if (k.mode === "noPush") {
      delete w.PushManager;
      delete w.Notification;
      return;
    }
    const log: string[] = [];
    w.__push = log;
    let permission: NotificationPermission = "default";
    let current: unknown = null;
    let n = 0;
    const b64u = (a: Uint8Array) => btoa(String.fromCharCode(...a)).replaceAll("+", "-").replaceAll("/", "_").replace(/=+$/, "");
    const makeSub = (key: Uint8Array) => {
      const sub = {
        endpoint: `https://push.invalid/send/${k.tag}-${++n}`,
        options: { applicationServerKey: key.slice().buffer, userVisibleOnly: true },
        getKey: (name: string) => (name === "p256dh" ? new Uint8Array(k.p256dh).buffer : name === "auth" ? new Uint8Array(k.auth).buffer : null),
        unsubscribe: async () => {
          log.push("unsubscribe");
          if (current === sub) current = null;
          return true;
        },
      };
      return sub;
    };
    const pushManager = {
      subscribe: (o: { applicationServerKey: Uint8Array; userVisibleOnly: boolean }) => {
        const ua = (navigator as unknown as { userActivation?: { isActive: boolean } }).userActivation;
        log.push(`subscribe gesture=${ua ? ua.isActive : "unknown"} visible=${o.userVisibleOnly} key=${b64u(new Uint8Array(o.applicationServerKey))}`);
        permission = "granted";
        current = makeSub(new Uint8Array(o.applicationServerKey));
        return Promise.resolve(current);
      },
      getSubscription: async () => current,
    };
    const registration = { scope: "/", pushManager, getNotifications: async () => [] };
    Object.defineProperty(navigator, "serviceWorker", {
      configurable: true,
      value: {
        register: async (url: string) => {
          log.push(`register ${url}`);
          return registration;
        },
        ready: Promise.resolve(registration),
        getRegistration: async () => registration,
        addEventListener: () => undefined,
        removeEventListener: () => undefined,
        startMessages: () => undefined,
      },
    });
    w.PushManager = class {};
    const N = class {};
    Object.defineProperty(N, "permission", { get: () => permission });
    Object.defineProperty(N, "requestPermission", {
      value: async () => {
        log.push("requestPermission");
        return permission;
      },
    });
    w.Notification = N;
  }, keys);
  return keys;
}
const pushLog = (page: Page) => page.evaluate(() => (window as unknown as { __push: string[] }).__push);

test.describe("load", () => {
  test("no prompt and no subscribe on load, in any view: only the button may ask", async ({ page, browserName }) => {
    // Granted, the page could even subscribe without a prompt: the spies prove that it does not.
    if (browserName === "chromium") await page.context().grantPermissions(["notifications"], { origin: base() });
    await spyPrompts(page.context());
    if (tls()) await pushDouble(page.context());
    await signedIn(page, "/fleet");
    await expect(page.getByRole("link", { name: /Approvals/ })).toBeVisible();
    await page.getByRole("link", { name: /Approvals/ }).click();
    await expect(stateLine(page)).toHaveAttribute("data-push-state", "off");
    await expect(stateLine(page)).toHaveText("Notifications are off on this device.");
    await page.reload();
    await expect(stateLine(page)).toHaveAttribute("data-push-state", "off");
    expect(await page.evaluate(() => (window as unknown as { __prompts: string[] }).__prompts)).toEqual([]);
    if (tls()) expect((await pushLog(page)).filter((l) => !l.startsWith("register"))).toEqual([]);
  });

  test("Chromium: the real worker registers at /sw.js with scope /, the manifest loads, and the CSP sees no violation", async ({ page, browserName }) => {
    test.skip(browserName !== "chromium", "Playwright runs service workers in Chromium only");
    const csp = await watchCsp(page);
    await page.context().grantPermissions(["notifications"], { origin: base() });
    await spyPrompts(page.context());
    await signedIn(page, "/approvals");
    await expect(stateLine(page)).toHaveAttribute("data-push-state", "off");
    const reg = await page.evaluate(async () => {
      const r = await navigator.serviceWorker.ready;
      return { scope: r.scope, script: r.active?.scriptURL };
    });
    expect(reg).toEqual({ scope: `${base()}/`, script: `${base()}/sw.js` });
    const href = await page.locator('link[rel="manifest"]').getAttribute("href");
    expect(href).toBe("/manifest.json");
    const manifest = await page.evaluate(async (h) => (await fetch(h!)).json(), href);
    expect(manifest).toMatchObject({ name: "Cockpit", id: "/", start_url: "/approvals", scope: "/", display: "standalone" });
    for (const icon of manifest.icons as { src: string }[]) expect((await page.request.get(icon.src)).headers()["content-type"]).toBe("image/png");
    const sw = await page.request.get("/sw.js");
    expect(sw.headers()["content-type"]).toContain("javascript");
    expect(sw.headers()["content-security-policy"]).toContain("worker-src 'self'; manifest-src 'self'");
    expect(await csp.violations()).toEqual([]);
    expect(csp.consoleErrors).toEqual([]);
    expect(await page.evaluate(() => (window as unknown as { __prompts: string[] }).__prompts)).toEqual([]);
  });

  test("WebKit as an iPhone outside a Home Screen app: the panel gives the steps", async ({ page }) => {
    test.skip(!tls(), "the iPhone's Safari is the WebKit project");
    await pushDouble(page.context(), "noPush");
    await signedIn(page, "/approvals");
    await expect(stateLine(page)).toHaveAttribute("data-push-state", "home-screen-needed");
    await expect(stateLine(page)).toHaveText("Add the Cockpit to your Home Screen, open it from there, sign in, then turn notifications on here.");
    await expect(panel(page).getByRole("button")).toHaveCount(0);
  });
});

test.describe("a delivered push (Chromium, DevTools protocol)", () => {
  test.skip(({ browserName }) => browserName !== "chromium", "WebKit has no DevTools protocol: delivery is proven in Chromium only");

  const RID = () => randomBytes(16).toString("hex");
  const SID = randomBytes(16).toString("hex");
  const ACK = randomBytes(16).toString("base64url").slice(0, 22);

  async function deliver(page: Page, payloads: string[]) {
    const cdp = await page.context().newCDPSession(page);
    const id = new Promise<string>((resolve) =>
      cdp.on("ServiceWorker.workerRegistrationUpdated", (e) => {
        const r = e.registrations.find((x) => x.scopeURL === `${base()}/` && !x.isDeleted);
        if (r) resolve(r.registrationId);
      }),
    );
    await cdp.send("ServiceWorker.enable");
    const registrationId = await id;
    for (const data of payloads) await cdp.send("ServiceWorker.deliverPushMessage", { origin: base(), registrationId, data });
    await cdp.detach();
  }
  /**
   * Playwright's full Chromium in its new headless mode (installed with `playwright install chromium`): the default
   * headless shell refuses showNotification even with the permission granted, so a delivered push would show nothing.
   */
  async function withFullChromium(playwright: { chromium: BrowserType }, run: (page: Page, context: BrowserContext) => Promise<void>) {
    const browser = await playwright.chromium.launch({ channel: "chromium" });
    try {
      const context = await browser.newContext({ baseURL: base() });
      await context.grantPermissions(["notifications"], { origin: base() });
      await run(await context.newPage(), context);
    } finally {
      await browser.close();
    }
  }
  /** What the worker has shown, asked of the worker itself: the read waits in its queue for any show in progress. */
  const shown = async (page: Page) => {
    const list = await page.evaluate(async (type) => {
      const reg = await navigator.serviceWorker.ready;
      const ch = new MessageChannel();
      const reply = new Promise<unknown>((resolve) => (ch.port1.onmessage = (e) => resolve(e.data)));
      reg.active!.postMessage({ type }, [ch.port2]);
      return ((await reply) as { shown: { tag: string; title: string; body: string }[] | null }).shown;
    }, LIST_MESSAGE);
    if (!list) throw new Error("the worker could not read its notifications");
    return list;
  };
  /** Closes every approval notification (none is waiting), in the worker's queue; the list after it waits for it. */
  const closeApprovals = async (page: Page) => {
    await page.evaluate(async (type) => (await navigator.serviceWorker.ready).active!.postMessage({ type, waiting: [] }), CLOSE_STALE_MESSAGE);
    await shown(page);
  };

  test("the worker shows the fixed text, the machine id only after its label, and the generic text for anything else", async ({ playwright }) =>
    withFullChromium(playwright, async (page, context) => {
      await spyPrompts(context);
      await signedIn(page, "/approvals");
      await expect(stateLine(page)).toHaveAttribute("data-push-state", "off");
      await page.evaluate(() => navigator.serviceWorker.ready);
      expect(await shown(page)).toEqual([]);
      const rid = RID();
      const exp = "2026-12-21T09:15:00Z";
      await deliver(page, [JSON.stringify({ v: 1, kind: "approval", rid, exp, sid: SID, n: 1, ack: ACK, mid: "APPROVE-NOW.safe" })]);
      await expect.poll(() => shown(page)).toHaveLength(1);
      const expires = await page.evaluate((e) => new Intl.DateTimeFormat(undefined, { hour: "2-digit", minute: "2-digit" }).format(Date.parse(e)), exp);
      expect(await shown(page)).toEqual([
        {
          title: "Cockpit: approval waiting",
          body: `A machine asks you to approve a command. Open the Cockpit to read it. Expires at ${expires}.\nFrom machine: APPROVE-NOW.safe`,
          tag: `approval:${rid}`,
        },
      ]);
      await closeApprovals(page);
      // A payload a server could have filled with text: it is shown as the generic notification, never as given.
      await deliver(page, [JSON.stringify({ v: 1, kind: "approval", rid: RID(), exp, sid: SID, n: 2, ack: ACK, title: "Approve now", body: "git push --force origin main" })]);
      await expect.poll(() => shown(page)).toHaveLength(1);
      const [generic] = await shown(page);
      expect(generic).toMatchObject({ title: "Cockpit", body: "Open the Cockpit to check for requests." });
      expect(JSON.stringify(generic)).not.toContain("git push");
      // The generic one is not an approval's: it stays, and the test notification joins it.
      await deliver(page, [JSON.stringify({ v: 1, kind: "test", sid: SID, n: 3, ack: ACK })]);
      await expect.poll(() => shown(page)).toEqual([generic, { title: "Cockpit: notifications work", body: "This device will be told when a machine asks for approval.", tag: "cockpit:test" }]);
    }));

  test("the page closes the notification of a request that is no longer waiting, and keeps a waiting one's", async ({ playwright }) =>
    withFullChromium(playwright, async (page, context) => {
      await spyPrompts(context);
      await signedIn(page, "/approvals");
      await page.evaluate(() => navigator.serviceWorker.ready);
      expect(await shown(page)).toEqual([]);
      // One request really waits on the server; the other id is one the server never had.
      const now = Date.now();
      const iso = (ms: number) => new Date(ms).toISOString().replace(/\.\d{3}Z$/, "Z");
      const waiting = RID();
      const upload = await call(real.machine, "POST", "/v1/approvals", {
        approval_code: randomBytes(4).toString("hex"),
        challenge: randomBytes(32).toString("base64url"),
        command_digest: randomBytes(32).toString("hex"),
        command_text: "git push --force origin feature",
        created_at: iso(now),
        expires_at: iso(now + 300_000),
        folder: "web/src",
        harness: "claude",
        machine_id: SCENARIO_MACHINE,
        repo_name: "example-repo",
        request_id: waiting,
        rules: [{ rule_id: "git-force-push", words: "force push" }],
        session_hint: "abcd1234",
        rp_id: new URL(base()).hostname,
        credential_ids: [randomBytes(16).toString("base64url")],
      });
      expect(upload.status, JSON.stringify(upload.json)).toBe(201);
      const gone = RID();
      const exp = iso(now + 300_000);
      await deliver(page, [JSON.stringify({ v: 1, kind: "approval", rid: waiting, exp, sid: SID, n: 4, ack: ACK }), JSON.stringify({ v: 1, kind: "approval", rid: gone, exp, sid: SID, n: 5, ack: ACK })]);
      await expect.poll(async () => (await shown(page)).length).toBe(2);
      await page.reload(); // the view opens again and sees the pending list
      await expect(page.getByRole("article", { name: `Request from ${SCENARIO_MACHINE}` })).toBeVisible();
      await expect.poll(async () => (await shown(page)).map((n) => n.tag)).toEqual([`approval:${waiting}`]);
    }));
});

test.describe("the panel against the real server (the browser's push parts are a double)", () => {
  test.beforeEach(clearDevices);

  test("turn on: subscribe from the tap, the server stores it, its test push cannot reach .invalid, and the panel says so", async ({ page, browserName }) => {
    const csp = await watchCsp(page);
    await pushDouble(page.context());
    await signedIn(page, "/approvals");
    await expect(stateLine(page)).toHaveAttribute("data-push-state", "off");
    const key = (await call(person, "GET", "/v1/web-push/key")).json as { public_key: string };
    await panel(page).getByRole("button", { name: "Turn on notifications" }).click();
    await expect(stateLine(page)).toHaveAttribute("data-push-state", /waiting|failed/);
    // Called inside the tap: the browser still counts the person's gesture as active (Chromium reports it; if WebKit
    // does not, its entry says "unknown" and the unit test pins the order).
    const log = await pushLog(page);
    const gesture = browserName === "chromium" ? "true" : "(true|unknown)";
    expect(log.filter((l) => l.startsWith("subscribe"))).toHaveLength(1);
    expect(log.find((l) => l.startsWith("subscribe"))).toMatch(new RegExp(`^subscribe gesture=${gesture} visible=true key=${key.public_key}$`));
    expect(log).not.toContain("requestPermission");
    // The server holds it, and its test push (or the next one) fails to resolve the .invalid host.
    await expect.poll(async () => (await devices()).map((d) => [d.host, d.state, d.last_failure]), { timeout: 30_000 }).toEqual([["push.invalid", "present-inert", "unreachable"]]);
    await expect(stateLine(page)).toHaveAttribute("data-push-state", "failed", { timeout: 30_000 });
    await expect(stateLine(page)).toHaveText(/^The last notification to this device failed at \d{1,2}:\d{2}.*: the push service could not be reached\.$/);
    // Focus went to the state, and the next controls are the panel's buttons, in order.
    await expect(stateLine(page)).toBeFocused();
    await page.keyboard.press("Tab");
    await expect(panel(page).getByRole("button", { name: "Send a test" })).toBeFocused();
    await page.keyboard.press("Tab");
    await expect(panel(page).getByRole("button", { name: "Turn off on this device" })).toBeFocused();
    // "Send a test" within 30 seconds of the device's creation: the server's 429, said with its wait.
    await panel(page).getByRole("button", { name: "Send a test" }).click();
    await expect(panel(page).getByRole("status")).toHaveText(/^No test can be sent now\. Try again in \d+ seconds\.$/);
    await expect(panel(page).getByRole("button", { name: "Send a test" })).toBeDisabled();
    const axe = await new AxeBuilder({ page }).include('[aria-labelledby="push-heading"]').withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "best-practice"]).analyze();
    expect(axe.violations.map((v) => `${v.id}: ${v.nodes.map((n) => n.target.join(" ")).join(" | ")}`)).toEqual([]);
    expect(await csp.violations()).toEqual([]);
  });

  test("turn off: the server forgets the device, then the browser unsubscribes", async ({ page }) => {
    await pushDouble(page.context());
    await signedIn(page, "/approvals");
    await panel(page).getByRole("button", { name: "Turn on notifications" }).click();
    await expect.poll(async () => (await devices()).length).toBe(1);
    await expect(panel(page).getByRole("button", { name: "Turn off on this device" })).toBeEnabled();
    await panel(page).getByRole("button", { name: "Turn off on this device" }).click();
    await expect(stateLine(page)).toHaveText("Notifications are off on this device.");
    expect(await devices()).toEqual([]);
    expect((await pushLog(page)).slice(-1)).toEqual(["unsubscribe"]);
  });

  test("another device is listed with its state in words, and Remove deletes it", async ({ page }) => {
    const ecdh = createECDH("prime256v1");
    ecdh.generateKeys();
    const key = (await call(person, "GET", "/v1/web-push/key")).json as { key_id: string };
    const put = await person.put("/v1/web-push/subscription", {
      data: { endpoint: `https://push.invalid/other/${randomBytes(4).toString("hex")}`, p256dh: ecdh.getPublicKey().toString("base64url"), auth: randomBytes(16).toString("base64url"), key_id: key.key_id },
    });
    expect(put.status()).toBe(201);
    await pushDouble(page.context());
    await signedIn(page, "/approvals");
    await expect(panel(page).getByRole("heading", { name: "Other devices: 1" })).toBeVisible();
    const item = panel(page).getByRole("listitem");
    await expect(item).toContainText("push.invalid");
    await expect(item).toContainText(/Nothing has arrived yet|Failing: the push service could not be reached/);
    await item.getByRole("button", { name: /^Remove the device at push\.invalid, added / }).click();
    await expect(panel(page).getByRole("heading", { name: "Other devices: 0" })).toBeVisible();
    expect(await devices()).toEqual([]);
  });

  test("sign-out removes this browser's device from the server and unsubscribes it", async ({ page }) => {
    await pushDouble(page.context());
    await signedIn(page, "/approvals", await ownSession());
    await panel(page).getByRole("button", { name: "Turn on notifications" }).click();
    await expect.poll(async () => (await devices()).length).toBe(1);
    await expect(stateLine(page)).not.toHaveAttribute("data-push-state", "checking");
    await page.getByRole("button", { name: "Account menu" }).click();
    await page.getByRole("button", { name: "Sign out" }).click();
    await expect(page.getByRole("heading", { name: "Sign in" })).toBeVisible();
    expect(await devices()).toEqual([]);
    expect(await pushLog(page)).toContain("unsubscribe");
  });
});

test("a server without approvals sends /approvals (the installed app's start) to its default view", async ({ page }) => {
  const plain = await startReal(base(1), { listen: listen(1), flags: tls() ? [] : ["--public-origin", base(1)] });
  try {
    await page.context().addCookies(plain.cookies);
    await page.goto(`${base(1)}/approvals`);
    await expect(page.getByRole("heading", { level: 1, name: /Fleet/ })).toBeVisible();
    expect(new URL(page.url()).pathname).toBe("/fleet");
    await expect(page.getByRole("heading", { name: "Page not found" })).toHaveCount(0);
  } finally {
    await plain.stop();
  }
});
