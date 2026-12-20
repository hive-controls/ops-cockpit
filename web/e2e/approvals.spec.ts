// Phone approval against the real server, started with --approvals and its public origin. In Chromium the passkey
// ceremonies are real: a virtual authenticator over the DevTools protocol signs, and the test reads what the server
// stored and verifies each signature against the public key the page posted, so it proves the page sent real,
// unchanged bytes. Playwright's WebKit has no virtual authenticator (it has no DevTools protocol), so there the views
// run with navigator.credentials replaced by a double: the ceremonies are proven in Chromium only.
//
// A passkey needs a secure context on a DNS name: Chromium reaches its server at http://localhost (an RP ID cannot be
// an IP address). WebKit reaches its own at https://127.0.0.1 through the TLS front, which its double does not mind.
//
// COCKPIT_E2E_APPROVALS_OUT, when set, names a folder for the JSON fixtures (what the browser really sent) and the
// screenshots of one run. Unset, nothing is written.
import { execFileSync } from "node:child_process";
import { createHash, createPublicKey, randomBytes, verify } from "node:crypto";
import { mkdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { expect, request as playwrightRequest, test, type APIRequestContext, type BrowserContext, type Page } from "@playwright/test";
import { origin, tls } from "./harness";
import { call, cleanEnv, startReal, type Real } from "./realServer";

// Not one of the config's servers: this file owns ports 13 and 14 (harness.ts origin). Lower offsets from 10 to 12 would
// put the WebKit project's https port on a back port of the config's own https servers (tlsFront.mjs BEHIND).
const PORT = 13;
test.describe.configure({ mode: "serial" });

const OUT = process.env.COCKPIT_E2E_APPROVALS_OUT;
const save = (name: string, value: unknown) => {
  if (!OUT) return;
  mkdirSync(join(OUT, "approvals-S5-fixtures"), { recursive: true });
  writeFileSync(join(OUT, "approvals-S5-fixtures", name), JSON.stringify(value, null, 2) + "\n");
};
/** A screenshot in light and in dark, at the page's current size (Chromium only: one engine's pictures are enough). */
const shot = async (page: Page, name: string) => {
  if (!OUT || tls()) return;
  mkdirSync(join(OUT, "approvals-S5-shots"), { recursive: true });
  const width = page.viewportSize()?.width ?? 0;
  for (const scheme of ["light", "dark"] as const) {
    await page.emulateMedia({ colorScheme: scheme });
    await page.screenshot({ path: join(OUT, "approvals-S5-shots", `${name}-${width}px-${scheme}.png`) });
  }
  await page.emulateMedia({ colorScheme: "light" });
};

/** Where this file's server is: localhost for Chromium (a passkey needs a name), the https front for WebKit. */
const base = (offset = 0) => (tls() ? origin(PORT + offset) : origin(PORT + offset).replace("127.0.0.1", "localhost"));
const listen = (offset = 0) => (tls() ? undefined : `127.0.0.1:${new URL(base(offset)).port}`);
// eslint-disable-next-line no-empty-pattern -- Playwright reads the fixtures a function needs from this pattern
test.use({ baseURL: async ({}, provide: (url: string) => Promise<void>) => provide(base()) });

let real: Real;
let adminToken: string;
let read: APIRequestContext;
const machines = new Map<string, APIRequestContext>();

/** A per-machine token, issued the way the server's own command issues them, and a client that calls with it. */
async function machine(id: string): Promise<APIRequestContext> {
  const have = machines.get(id);
  if (have) return have;
  const token = execFileSync(real.exe, ["token", "issue", "--machine-id", id, "--data-dir", real.dir], { encoding: "utf8", env: cleanEnv(), stdio: ["ignore", "pipe", "pipe"] }).trim();
  const ctx = await playwrightRequest.newContext({ baseURL: base(), ignoreHTTPSErrors: true, extraHTTPHeaders: { Authorization: `Bearer ${token}` } });
  machines.set(id, ctx);
  return ctx;
}

test.beforeAll(async () => {
  test.setTimeout(240_000);
  adminToken = randomBytes(32).toString("hex");
  const flags = ["--approvals", ...(tls() ? [] : ["--public-origin", base()])];
  real = await startReal(base(), { flags, env: { OPS_COCKPIT_ADMIN_TOKEN: adminToken }, listen: listen() });
  read = await playwrightRequest.newContext({ baseURL: base(), ignoreHTTPSErrors: true, extraHTTPHeaders: { Authorization: `Bearer ${real.readToken}` } });
});
test.afterAll(async () => {
  for (const m of machines.values()) await m.dispose();
  machines.clear();
  await read?.dispose();
  await real?.stop();
});

const b64u = (b: Buffer | Uint8Array) => Buffer.from(b).toString("base64url");
const fromB64u = (s: string) => Buffer.from(s, "base64url");
const iso = (ms: number) => new Date(ms).toISOString().replace(/\.\d{3}Z$/, "Z");
const hex = (n: number) => randomBytes(n).toString("hex");

interface UploadOpts {
  command?: string;
  machineId?: string;
  ttlSec?: number;
  hints?: { rp_id: string; credential_ids: string[] };
  over?: Record<string, unknown>;
}
/** One request as a machine would upload it (contract 1.10 fields included; a 1.9 server ignores them). */
function uploadBody(o: UploadOpts = {}) {
  const now = Date.now();
  return {
    approval_code: hex(4),
    challenge: b64u(randomBytes(32)),
    command_digest: hex(32),
    command_text: o.command ?? "git push --force origin feature",
    created_at: iso(now),
    expires_at: iso(now + (o.ttlSec ?? 300) * 1000),
    folder: "web/src",
    harness: "claude",
    machine_id: o.machineId ?? "M1",
    repo_name: "example-repo",
    request_id: hex(16),
    rules: [{ rule_id: "git-force-push", words: "force push" }],
    session_hint: "abcd1234",
    rp_id: o.hints?.rp_id ?? new URL(base()).hostname,
    credential_ids: o.hints?.credential_ids ?? [b64u(randomBytes(16))],
    ...o.over,
  };
}
async function upload(o: UploadOpts = {}, as?: APIRequestContext) {
  const body = uploadBody(o);
  const r = await call(as ?? (await machine(body.machine_id)), "POST", "/v1/approvals", body);
  expect(r.status, JSON.stringify(r.json)).toBe(201);
  return body;
}
const stored = async (id: string) => (await call(read, "GET", `/v1/approvals/${id}`)).json;

async function signedIn(page: Page, path: string) {
  await page.context().addCookies(real.cookies);
  await page.goto(path);
}

/**
 * Until the server returns contract 1.10's two hints (its re-pin is a separate change), the approve tests add them to the
 * server's answers in the page's network, from the request as it was uploaded. Set to false once the server returns them.
 */
const HINTS_FROM_SERVER = false;
async function addHints(page: Page, hints: Map<string, { rp_id: string; credential_ids: string[] }>) {
  await page.route(/\/v1\/approvals(\/[0-9a-f]{32})?(\?.*)?$/, async (route) => {
    if (route.request().method() !== "GET") return route.continue();
    const res = await route.fetch();
    const body = await res.json();
    const add = (a: Record<string, unknown>) => (hints.has(a.request_id as string) && a.rp_id === undefined ? { ...a, ...hints.get(a.request_id as string) } : a);
    const json = Array.isArray(body.approvals) ? { ...body, approvals: body.approvals.map(add) } : add(body);
    await route.fulfill({ response: res, json });
  });
}

/** A virtual authenticator with user verification, as a phone with a passkey (Chromium only). */
async function authenticator(page: Page) {
  const cdp = await page.context().newCDPSession(page);
  await cdp.send("WebAuthn.enable", { enableUI: false });
  const { authenticatorId } = await cdp.send("WebAuthn.addVirtualAuthenticator", {
    options: { protocol: "ctap2", transport: "internal", hasResidentKey: true, hasUserVerification: true, isUserVerified: true, automaticPresenceSimulation: true },
  });
  return { cdp, authenticatorId };
}

/** navigator.credentials replaced by a double that records its input and answers fixed bytes (WebKit and view tests). */
async function credentialsDouble(context: BrowserContext) {
  await context.addInitScript(() => {
    const w = window as unknown as { __webauthn: unknown[]; __webauthnNative: boolean };
    w.__webauthn = [];
    // Playwright's WebKit build may have no WebAuthn at all: the double then supplies the API's objects as well.
    const g = window as unknown as Record<string, unknown>;
    const names = ["PublicKeyCredential", "AuthenticatorAssertionResponse", "AuthenticatorAttestationResponse"];
    w.__webauthnNative = names.every((n) => typeof g[n] === "function") && !!navigator.credentials;
    g.__webauthnEach = [...names.map((n) => `${n}: ${typeof g[n] === "function"}`), `navigator.credentials: ${!!navigator.credentials}`].join(", ");
    for (const n of names) if (typeof g[n] !== "function") g[n] = class {};
    if (!navigator.credentials) Object.defineProperty(navigator, "credentials", { configurable: true, value: {} });
    const buf = (...b: number[]) => new Uint8Array(b).buffer;
    // The prototypes' fields are getters, so the double's values are own properties defined over them.
    const fake = (rawId: ArrayBuffer, response: object) => Object.defineProperties(Object.create(PublicKeyCredential.prototype), { rawId: { value: rawId }, response: { value: response } });
    navigator.credentials.get = async (o?: CredentialRequestOptions) => {
      w.__webauthn.push({ kind: "get", rpId: o?.publicKey?.rpId, ids: o?.publicKey?.allowCredentials?.length });
      const r = Object.create(AuthenticatorAssertionResponse.prototype);
      Object.defineProperties(r, {
        authenticatorData: { value: buf(1, 2, 3) },
        clientDataJSON: { value: buf(4, 5, 6) },
        signature: { value: buf(7, 8) },
        userHandle: { value: null },
      });
      return fake(buf(9, 9, 9), r);
    };
    navigator.credentials.create = async () => {
      const r = Object.create(AuthenticatorAttestationResponse.prototype);
      Object.defineProperties(r, {
        clientDataJSON: { value: buf(11, 12) },
        getPublicKey: { value: () => buf(0x30, 0x59, 1, 2, 3) },
        getPublicKeyAlgorithm: { value: () => -7 },
        getTransports: { value: () => ["internal"] },
      });
      return fake(buf(9, 9, 9), r);
    };
  });
}

/** Verifies a passkey signature the way the machine will (ADR-0008 V10): over authenticatorData ‖ SHA-256(clientDataJSON). */
function signatureHolds(spki: string, alg: number, a: { authenticator_data: string; client_data_json: string; signature: string }) {
  const key = createPublicKey({ key: fromB64u(spki), format: "der", type: "spki" });
  const data = Buffer.concat([fromB64u(a.authenticator_data), createHash("sha256").update(fromB64u(a.client_data_json)).digest()]);
  if (alg === -8) return verify(null, data, key, fromB64u(a.signature));
  return verify("sha256", data, alg === -7 ? { key, dsaEncoding: "der" } : key, fromB64u(a.signature));
}
const clientData = (b: string) => JSON.parse(fromB64u(b).toString("utf8")) as { type: string; challenge: string; origin: string; crossOrigin?: boolean };

/** An enrolment as the machine creates it. */
async function enrolment(machineId: string, ttlSec = 300) {
  const now = Date.now();
  const body = {
    created_at: iso(now),
    enrolment_id: hex(16),
    expires_at: iso(now + ttlSec * 1000),
    label: "workstation-a",
    machine_id: machineId,
    pop_challenge: b64u(randomBytes(32)),
    reg_challenge: b64u(randomBytes(32)),
    rp_id: new URL(base()).hostname,
  };
  const r = await call(await machine(machineId), "POST", "/v1/approval-enrolments", body);
  expect(r.status, JSON.stringify(r.json)).toBe(201);
  return body;
}

// ---------------------------------------------------------------------------------------------------------------------
// The real ceremonies (Chromium)

test("enrol: the page registers a passkey and proves it; the stored registration and proof are real, and the code and fingerprint are the key's", async ({ page, browserName }) => {
  test.skip(browserName !== "chromium", "WebKit has no virtual authenticator in Playwright: the ceremony is proven in Chromium only");
  test.setTimeout(120_000);
  await page.setViewportSize({ width: 390, height: 844 });
  await authenticator(page);
  const intent = await enrolment("M1");
  save("enrolment-as-created.json", { origin: base(), rp_id: intent.rp_id, enrolment: intent });
  await signedIn(page, `/approvals/enrol/${intent.enrolment_id}`);
  await expect(page.getByRole("heading", { level: 1, name: "Enrol a passkey for phone approval" })).toBeVisible();
  await expect(page.getByText("workstation-a")).toBeVisible();
  await shot(page, "enrol-before");
  await page.setViewportSize({ width: 1280, height: 900 });
  await shot(page, "enrol-before");
  await page.setViewportSize({ width: 390, height: 844 });
  await page.getByRole("button", { name: /Step 1 of 2/ }).click();
  await page.getByRole("button", { name: /Step 2 of 2/ }).click();
  await expect(page.getByRole("heading", { level: 1, name: "Passkey registered: finish at the terminal" })).toBeVisible();
  await shot(page, "enrol-after");
  await page.setViewportSize({ width: 1280, height: 900 });
  await shot(page, "enrol-after");

  const e = (await call(read, "GET", `/v1/approval-enrolments/${intent.enrolment_id}`)).json;
  expect(e.state).toBe("completed");
  const c = e.completion;
  save("enrolment-completion-as-posted.json", { origin: base(), rp_id: intent.rp_id, completion: c });
  // The registration: type, challenge, origin.
  const reg = clientData(c.client_data_json);
  expect(reg).toMatchObject({ type: "webauthn.create", challenge: intent.reg_challenge, origin: base() });
  expect(reg.crossOrigin ?? false).toBe(false);
  // The proof: a real signature by the posted key over the proof challenge, for this RP ID, with UP and UV.
  const pop = clientData(c.proof.client_data_json);
  expect(pop).toMatchObject({ type: "webauthn.get", challenge: intent.pop_challenge, origin: base() });
  expect(signatureHolds(c.public_key_spki, c.public_key_alg, c.proof)).toBe(true);
  const ad = fromB64u(c.proof.authenticator_data);
  expect(ad.subarray(0, 32).equals(createHash("sha256").update(intent.rp_id).digest())).toBe(true);
  expect(ad[32]! & 0x05).toBe(0x05);
  expect(c.proof.credential_id).toBe(c.credential_id);
  // The code and fingerprint on screen are those of the stored key, computed here from the definition.
  const lp = (b: Buffer) => Buffer.concat([Buffer.from([b.length >>> 24, (b.length >>> 16) & 255, (b.length >>> 8) & 255, b.length & 255]), b]);
  const spki = fromB64u(c.public_key_spki);
  const code = createHash("sha256").update(Buffer.concat([lp(Buffer.from("opskit-approval-enrol-code/v1")), lp(fromB64u(intent.reg_challenge)), lp(spki)])).digest("hex").slice(0, 8);
  const fp = createHash("sha256").update(spki).digest("hex").replace(/(.{4})(?=.)/g, "$1 ");
  await expect(page.getByText(code, { exact: true })).toBeVisible();
  await expect(page.getByText(fp, { exact: true })).toBeVisible();

  // Completed: a reload shows a plain page and no prompt.
  await page.reload();
  await expect(page.getByRole("heading", { level: 1, name: "This enrolment is already completed" })).toBeVisible();
  await expect(page.getByRole("button", { name: /Step 1/ })).toHaveCount(0);
});

/**
 * Enrol on this page's own virtual authenticator, then approve two requests with that passkey and verify what the server
 * stored. `intercept`: the two hints are added to the server's answers in the page's network (until the server returns
 * them itself, HINTS_FROM_SERVER).
 */
async function approveFlow(page: Page, machineId: string, intercept: boolean) {
  await page.setViewportSize({ width: 390, height: 844 });
  const { cdp, authenticatorId } = await authenticator(page);
  // Enrol on this page's authenticator first (the enrolment test's authenticator went with its page).
  const intent = await enrolment(machineId);
  await signedIn(page, `/approvals/enrol/${intent.enrolment_id}`);
  await page.getByRole("button", { name: /Step 1 of 2/ }).click();
  await page.getByRole("button", { name: /Step 2 of 2/ }).click();
  await expect(page.getByRole("heading", { level: 1, name: "Passkey registered: finish at the terminal" })).toBeVisible();
  const c = (await call(read, "GET", `/v1/approval-enrolments/${intent.enrolment_id}`)).json.completion;
  const { credentials } = await cdp.send("WebAuthn.getCredentials", { authenticatorId });
  expect(credentials.map((x) => x.credentialId)).toContain(Buffer.from(c.credential_id, "base64url").toString("base64"));

  const hints = { rp_id: intent.rp_id, credential_ids: [c.credential_id] };
  const body = await upload({ machineId, hints });
  if (intercept) save("request-as-uploaded.json", { origin: base(), rp_id: intent.rp_id, request: body });
  const added = new Map([[body.request_id, hints]]);
  if (intercept) await addHints(page, added);
  await page.goto("/approvals");
  const card = page.getByRole("article", { name: `Request from ${machineId}` });
  await expect(card).toBeVisible();
  await card.locator(".cmd__end").scrollIntoViewIfNeeded();
  await card.getByRole("button", { name: "Approve with passkey" }).click();
  await expect(page.getByText(`Sent; waiting for ${machineId} to check it.`)).toBeVisible();
  if (intercept) await shot(page, "sent");

  const a = await stored(body.request_id);
  expect(a.state).toBe("approved");
  if (intercept) save("assertion-as-posted.json", { origin: base(), rp_id: intent.rp_id, request_id: body.request_id, assertion: a.assertion });
  const cd = clientData(a.assertion.client_data_json);
  expect(cd).toMatchObject({ type: "webauthn.get", challenge: body.challenge, origin: base() });
  expect(signatureHolds(c.public_key_spki, c.public_key_alg, a.assertion)).toBe(true);
  expect(a.assertion.credential_id).toBe(c.credential_id);
  const ad = fromB64u(a.assertion.authenticator_data);
  expect(ad.subarray(0, 32).equals(createHash("sha256").update(intent.rp_id).digest())).toBe(true);
  expect(ad[32]! & 0x05).toBe(0x05); // user present and user verified

  // The machine reports: the wake carries the id, the card reads it again.
  const m2 = await machine(machineId);
  expect((await call(m2, "POST", `/v1/approvals/${body.request_id}/status`, { state: "applied", at: iso(Date.now()) })).status).toBe(204);
  await expect(page.getByText(new RegExp(`${machineId} reported: applied`))).toBeVisible();

  // A second one that the machine rejects: the check's name is shown.
  const second = await upload({ machineId, hints, command: "git push --force origin other" });
  added.set(second.request_id, hints);
  await page.reload();
  const card2 = page.getByRole("article", { name: `Request from ${machineId}` });
  await card2.locator(".cmd__end").scrollIntoViewIfNeeded();
  await card2.getByRole("button", { name: "Approve with passkey" }).click();
  await expect(page.getByText(`Sent; waiting for ${machineId} to check it.`)).toBeVisible();
  expect((await call(m2, "POST", `/v1/approvals/${second.request_id}/status`, { state: "rejected", check: "V5", at: iso(Date.now()) })).status).toBe(204);
  await expect(page.getByText(`${machineId} reported: rejected by the machine (check V5).`)).toBeVisible();
  if (intercept) {
    await shot(page, "rejected");
    await page.setViewportSize({ width: 1280, height: 900 });
    await shot(page, "rejected");
  }
}

test("approve (hints added in the page's network until the server returns them): the page signs the request's own challenge and posts the raw assertion; the machine's status then shows", async ({ page, browserName }) => {
  test.skip(browserName !== "chromium", "WebKit has no virtual authenticator in Playwright: the ceremony is proven in Chromium only");
  test.skip(HINTS_FROM_SERVER, "the server returns the hints: the test below runs instead");
  test.setTimeout(120_000);
  await approveFlow(page, "M2", true);
});

test("approve with the server's own hints (contract 1.10 on the server), no interception", async ({ page, browserName }) => {
  test.skip(browserName !== "chromium", "WebKit has no virtual authenticator in Playwright: the ceremony is proven in Chromium only");
  test.fixme(!HINTS_FROM_SERVER, "waiting for the server to return rp_id and credential_ids (the contract 1.10 re-pin)");
  test.setTimeout(120_000);
  await approveFlow(page, "M9", false);
});

// ---------------------------------------------------------------------------------------------------------------------
// The views (both engines; WebKit with the credentials double)

test("a pending card shows every field; a 1,024-character command with double and trailing spaces wraps at phone width, never scrolls sideways, and Approve waits for its end", async ({ page, context }) => {
  await credentialsDouble(context);
  await page.setViewportSize({ width: 390, height: 640 });
  const command = ("git push --force origin  feature-branch-name " + "x".repeat(60) + " ").repeat(20).slice(0, 1023) + " ";
  expect(command.length).toBe(1024);
  const body = await upload({ machineId: "Case-M", command });
  if (!HINTS_FROM_SERVER) await addHints(page, new Map([[body.request_id, { rp_id: body.rp_id, credential_ids: body.credential_ids }]]));
  await signedIn(page, "/approvals");
  const card = page.getByRole("article", { name: "Request from Case-M" });
  await expect(card).toBeVisible();
  for (const t of ["Case-M", "example-repo", "web/src", "claude", "abcd1234", "force push", body.approval_code, "1,024 characters"]) await expect(card.getByText(t, { exact: true })).toBeVisible();
  await expect(card.getByText(/Expires in \d:\d\d/)).toBeVisible();
  const native = await page.evaluate(() => ({
    all: (window as unknown as { __webauthnNative: boolean }).__webauthnNative,
    each: (window as unknown as { __webauthnEach: string }).__webauthnEach,
  }));
  test.info().annotations.push({ type: "webauthn in this engine before the double", description: JSON.stringify(native) });
  console.log(`webauthn in ${test.info().project.name} before the double: ${JSON.stringify(native)}`);
  const box = card.getByRole("group", { name: "The whole command" });
  expect(await box.textContent()).toBe(command);
  expect(await box.locator(".cmd__sp").count()).toBe(command.split(" ").length - 1);
  const sideways = await page.evaluate(() => ({ page: document.documentElement.scrollWidth - window.innerWidth, box: (() => { const b = document.querySelector(".cmd")!; return b.scrollWidth - b.clientWidth; })() }));
  expect(sideways.page).toBeLessThanOrEqual(0);
  expect(sideways.box).toBeLessThanOrEqual(0);
  await shot(page, "pending-top");
  const approve = card.getByRole("button", { name: "Approve with passkey" });
  await expect(approve).toBeDisabled();
  await expect(card.getByText("Read the whole command first: Approve is enabled once its end has been on screen.")).toBeVisible();
  await card.locator(".cmd__end").scrollIntoViewIfNeeded();
  await expect(approve).toBeEnabled();
  await shot(page, "pending-end");
  await page.setViewportSize({ width: 1280, height: 900 });
  await shot(page, "pending-top");
  // Clean up: refuse it so later tests see their own cards only.
  expect((await call(real.human, "POST", `/v1/approvals/${body.request_id}/deny`, {})).status).toBe(200);
});

test("an admin upload is marked as not from an enrolled machine and has no Approve; Refuse works with a reason", async ({ page, context }) => {
  await credentialsDouble(context);
  await page.setViewportSize({ width: 390, height: 844 });
  const admin = await playwrightRequest.newContext({ baseURL: base(), ignoreHTTPSErrors: true, extraHTTPHeaders: { Authorization: `Bearer ${adminToken}` } });
  const body = await upload({ machineId: "ghost-1" }, admin);
  await admin.dispose();
  expect((await stored(body.request_id)).uploader).toBe("admin");
  await signedIn(page, "/approvals");
  const card = page.getByRole("article", { name: "Request from ghost-1" });
  await expect(card.getByText("admin upload: not from an enrolled machine")).toBeVisible();
  await expect(card.getByRole("button", { name: /Approve/ })).toHaveCount(0);
  await shot(page, "admin");
  await page.setViewportSize({ width: 1280, height: 900 });
  await shot(page, "admin");
  await page.setViewportSize({ width: 390, height: 844 });
  await card.getByRole("button", { name: "Refuse" }).click();
  await card.getByLabel("Reason (optional)").fill("not a real machine");
  await card.getByRole("button", { name: "Refuse this request" }).click();
  await expect(page.getByText("Refused.", { exact: true })).toBeVisible();
  const a = await stored(body.request_id);
  expect(a.state).toBe("denied");
  expect(a.reason).toBe("not a real machine");
  expect(a.assertion).toBeUndefined();
});

test("a second decision: the server answers 409, the page reads the stored state and shows it, and sends nothing again", async ({ page, context }) => {
  await credentialsDouble(context);
  const body = await upload({ machineId: "M3" });
  // No wake reaches the page, so its card is still pending when the person taps.
  await page.route("**/v1/fleet-events/stream", (r) => r.abort());
  if (!HINTS_FROM_SERVER) await addHints(page, new Map([[body.request_id, { rp_id: body.rp_id, credential_ids: body.credential_ids }]]));
  const posts: string[] = [];
  page.on("request", (r) => {
    if (r.method() === "POST" && r.url().includes("/v1/approvals/")) posts.push(r.url());
  });
  await signedIn(page, "/approvals");
  const card = page.getByRole("article", { name: "Request from M3" });
  await expect(card).toBeVisible();
  expect((await call(real.human, "POST", `/v1/approvals/${body.request_id}/deny`, { reason: "first answer" })).status).toBe(200);
  await card.locator(".cmd__end").scrollIntoViewIfNeeded();
  await card.getByRole("button", { name: "Approve with passkey" }).click();
  await expect(page.getByText("Already answered: refused by a person.")).toBeVisible();
  expect(posts).toHaveLength(1);
  expect((await stored(body.request_id)).state).toBe("denied");
});

test("expiry by the page's own count: the card counts down, ends, and the page reads the request again", async ({ page, context }) => {
  test.setTimeout(60_000);
  await credentialsDouble(context);
  const body = await upload({ machineId: "M4", ttlSec: 6 });
  await signedIn(page, "/approvals");
  const card = page.getByRole("article", { name: "Request from M4" });
  await expect(card.getByText(/Expires in 0:0\d/)).toBeVisible();
  await expect(card).toHaveCount(0, { timeout: 20_000 }); // re-read: it left pending
  const decided = page.locator(".approval--decided").filter({ hasText: body.command_text }).filter({ hasText: "M4" });
  await expect(decided.getByText("expired before anyone answered")).toBeVisible();
  await page.setViewportSize({ width: 390, height: 844 });
  await decided.scrollIntoViewIfNeeded();
  await shot(page, "decided");
  await page.setViewportSize({ width: 1280, height: 900 });
  await shot(page, "decided");
});

test("a wake from a second browser updates the first, and the nav dot follows the pending list", async ({ page, browser }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await signedIn(page, "/fleet");
  const nav = page.getByRole("navigation", { name: "Primary" });
  await expect(nav.getByRole("link", { name: "Approvals", exact: true })).toBeVisible();
  const body = await upload({ machineId: "M5" });
  // The upload's wake: the dot appears, with no count.
  const dotted = nav.getByRole("link", { name: "Approvals, requests waiting" });
  await expect(dotted).toBeVisible();
  expect(await dotted.textContent()).not.toMatch(/\d/);
  await page.goto("/approvals");
  await expect(page.getByRole("article", { name: "Request from M5" })).toBeVisible();

  const other = await browser.newContext({ ignoreHTTPSErrors: true, baseURL: base() });
  const second = await other.newPage();
  await second.context().addCookies(real.cookies);
  await second.goto("/approvals");
  const theirs = second.getByRole("article", { name: "Request from M5" });
  await theirs.getByRole("button", { name: "Refuse" }).click();
  await theirs.getByRole("button", { name: "Refuse this request" }).click();
  await expect(second.getByText("Refused.", { exact: true })).toBeVisible();
  await other.close();

  await expect(page.getByRole("article", { name: "Request from M5" })).toHaveCount(0);
  await expect(nav.getByRole("link", { name: "Approvals", exact: true })).toBeVisible();
  expect((await stored(body.request_id)).state).toBe("denied");
});

test("hostile text in every text field is rendered as text", async ({ page }) => {
  const evil = "<img src=x onerror=window.__pwned=1>";
  const body = await upload({
    machineId: "M6",
    command: `echo ${evil}`,
    over: { repo_name: "<b>repo<b>", folder: "<i>dir", harness: "<script>", session_hint: "<u>a</u>", rules: [{ rule_id: "<em>id", words: "<em>words</em>" }] },
  });
  expect((await call(real.human, "POST", `/v1/approvals/${body.request_id}/deny`, { reason: `${evil} \uFFFD` })).status).toBe(200);
  const live = await upload({ machineId: "M6", command: `echo ${evil} again`, over: { repo_name: "<b>repo<b>", folder: "<i>dir", harness: "<script>", session_hint: "<u>a</u>" } });
  await signedIn(page, "/approvals");
  await expect(page.getByRole("article", { name: "Request from M6" }).getByText("<script>", { exact: true })).toBeVisible();
  await expect(page.getByText(`${evil} \uFFFD`)).toBeVisible();
  const injected = await page.evaluate(() => ({
    pwned: (window as unknown as { __pwned?: number }).__pwned,
    tags: document.querySelectorAll("main img, main script, main b, main i, main u, main em").length,
  }));
  expect(injected).toEqual({ pwned: undefined, tags: 0 });
  expect((await call(real.human, "POST", `/v1/approvals/${live.request_id}/deny`, {})).status).toBe(200);
});

// ---------------------------------------------------------------------------------------------------------------------
// The enrolment page's other states, and the deep link through sign-in

test("an enrolment that is expired by the page's count, or unknown, gets a plain page and no prompt", async ({ page, context }) => {
  test.setTimeout(60_000);
  await credentialsDouble(context);
  const intent = await enrolment("M7", 4);
  await signedIn(page, `/approvals/enrol/${intent.enrolment_id}`);
  await expect(page.getByRole("button", { name: /Step 1 of 2/ })).toBeVisible();
  await expect(page.getByRole("heading", { level: 1, name: "This enrolment has expired" })).toBeVisible({ timeout: 15_000 });
  await expect(page.getByRole("button", { name: /Step 1/ })).toHaveCount(0);
  await page.reload();
  await expect(page.getByRole("heading", { level: 1, name: "This enrolment has expired" })).toBeVisible();
  await page.goto(`/approvals/enrol/${hex(16)}`);
  await expect(page.getByRole("heading", { level: 1, name: "No such enrolment" })).toBeVisible();
});

test("the enrolment link works as a deep link through sign-in", async ({ browser }) => {
  const intent = await enrolment("M8");
  const ctx = await browser.newContext({ ignoreHTTPSErrors: true, baseURL: base() });
  const page = await ctx.newPage();
  await page.goto(`/approvals/enrol/${intent.enrolment_id}`);
  await expect(page.getByRole("heading", { level: 1, name: "Sign in" })).toBeVisible();
  await page.getByLabel("Login secret").fill(real.loginSecret);
  await page.getByRole("button", { name: "Continue" }).click();
  await expect(page.getByRole("heading", { level: 1, name: "Enrol a passkey for phone approval" })).toBeVisible();
  expect(new URL(page.url()).pathname).toBe(`/approvals/enrol/${intent.enrolment_id}`);
  await ctx.close();
});

// ---------------------------------------------------------------------------------------------------------------------
// Without the capability

test("without --approvals: no nav item, no route, and no approvals request", async ({ browser }) => {
  test.setTimeout(240_000);
  const off = await startReal(base(1), { listen: listen(1), flags: tls() ? [] : ["--public-origin", base(1)] });
  try {
    const ctx = await browser.newContext({ ignoreHTTPSErrors: true, baseURL: base(1) });
    await ctx.addCookies(off.cookies);
    const page = await ctx.newPage();
    const asked: string[] = [];
    page.on("request", (r) => {
      if (r.url().includes("/v1/approval")) asked.push(r.url());
    });
    await page.goto("/fleet");
    await expect(page.getByRole("navigation", { name: "Primary" }).getByRole("link", { name: "Rooms" })).toBeVisible();
    await expect(page.getByRole("link", { name: /Approvals/ })).toHaveCount(0);
    await page.goto("/approvals");
    await expect(page.getByRole("heading", { level: 1, name: "Page not found" })).toBeVisible();
    await page.goto(`/approvals/enrol/${hex(16)}`);
    await expect(page.getByRole("heading", { level: 1, name: "Page not found" })).toBeVisible();
    expect(asked).toEqual([]);
    await ctx.close();
  } finally {
    await off.stop();
  }
});
