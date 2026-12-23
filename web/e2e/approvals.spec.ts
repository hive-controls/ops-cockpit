// Phone approval against the real server, started with --approvals and its public origin. In Chromium the passkey
// ceremonies are real: a virtual authenticator over the DevTools protocol signs, and the test reads what the server
// stored and verifies each signature against the public key the page posted, so it proves the page sent real,
// unchanged bytes. Playwright's WebKit has no virtual authenticator (it has no DevTools protocol), so there the views
// run with navigator.credentials replaced by a double: the ceremonies are proven in Chromium only.
//
// A passkey needs a secure context on a DNS name: Chromium reaches its server at http://localhost (an RP ID cannot be
// an IP address). WebKit reaches its own at https://127.0.0.1 through the TLS front, which its double does not mind.
//
// A card's buttons arm only once the end of its command was really visible and the buttons have not moved for a second
// (src/approvals/gate.ts); Playwright's clicks wait for that. The list never moves a card by itself: the reviewer's
// sequences (a request arriving above the one being read, a card above it leaving) are pinned below.
//
// COCKPIT_E2E_APPROVALS_OUT, when set, names a folder for the JSON fixtures (what the browser really sent, from one
// enrolment and one key) and the screenshots of one run. Unset, nothing is written.
import { execFileSync } from "node:child_process";
import { createHash, createPublicKey, randomBytes, verify } from "node:crypto";
import { mkdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { expect, request as playwrightRequest, test, type APIRequestContext, type BrowserContext, type Locator, type Page } from "@playwright/test";
import { origin, tls } from "./harness";
import { call, cleanEnv, startReal, type Real } from "./realServer";

// Not one of the config's servers: this file owns ports 13 and 14 (harness.ts origin). Lower offsets from 10 to 12 would
// put the WebKit project's https port on a back port of the config's own https servers (tlsFront.mjs BEHIND).
const PORT = 13;
test.describe.configure({ mode: "serial" });

const OUT = process.env.COCKPIT_E2E_APPROVALS_OUT;
// COCKPIT_E2E_CPU_THROTTLE=<rate>, when set, slows Chromium's CPU by that factor in every test here (a local stress run).
const THROTTLE = Number(process.env.COCKPIT_E2E_CPU_THROTTLE ?? 0);
test.beforeEach(async ({ page, browserName }) => {
  if (THROTTLE > 1 && browserName === "chromium") await (await page.context().newCDPSession(page)).send("Emulation.setCPUThrottlingRate", { rate: THROTTLE });
});
const save = (name: string, value: unknown) => {
  if (!OUT) return;
  mkdirSync(join(OUT, "approvals-S5-fixtures"), { recursive: true });
  writeFileSync(join(OUT, "approvals-S5-fixtures", name), JSON.stringify(value, null, 2) + "\n");
};
const note = (name: string, text: string) => {
  if (!OUT) return;
  mkdirSync(join(OUT, "approvals-S5-fixtures"), { recursive: true });
  writeFileSync(join(OUT, "approvals-S5-fixtures", name), text);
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
/**
 * The RP ID a machine would have pinned for this test's origin: its host. WebKit's origin is an IP address, which cannot
 * be an RP ID (the server refuses one); its tests use a double for the passkey, so a made-up name stands in.
 */
function rpId(): string {
  const h = new URL(base()).hostname;
  return /^[0-9.]+$/.test(h) || h.startsWith("[") ? "cockpit.example.test" : h;
}
/** One request as a machine would upload it, with contract 1.10's rp_id and credential_ids. */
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
    rp_id: o.hints?.rp_id ?? rpId(),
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
      const ch = new Uint8Array(o?.publicKey?.challenge as ArrayBuffer);
      w.__webauthn.push({ kind: "get", rpId: o?.publicKey?.rpId, ids: o?.publicKey?.allowCredentials?.length, challenge: btoa(String.fromCharCode(...ch)).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/, "") });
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
    rp_id: rpId(),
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
  await signedIn(page, `/approvals/enrol/${intent.enrolment_id}`);
  await expect(page.getByRole("heading", { level: 1, name: "Enroll a passkey for phone approval" })).toBeVisible();
  await expect(page.getByText("workstation-a")).toBeVisible();
  await page.getByRole("button", { name: /Step 1 of 2/ }).click();
  await page.getByRole("button", { name: /Step 2 of 2/ }).click();
  await expect(page.getByRole("heading", { level: 1, name: "Passkey registered: finish at the terminal" })).toBeVisible();

  const e = (await call(read, "GET", `/v1/approval-enrolments/${intent.enrolment_id}`)).json;
  expect(e.state).toBe("completed");
  const c = e.completion;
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
  await expect(page.getByRole("heading", { level: 1, name: "This link was already used" })).toBeVisible();
  await expect(page.getByRole("button", { name: /Step 1/ })).toHaveCount(0);
});

/**
 * Enrol on this page's own virtual authenticator, then approve two requests with that passkey and verify what the server
 * stored. The requests carry the new credential id and this origin's host as rp_id; the page reads both from the server.
 */
async function approveFlow(page: Page, machineId: string) {
  await page.setViewportSize({ width: 390, height: 844 });
  const { cdp, authenticatorId } = await authenticator(page);
  // Enrol on this page's authenticator first (the enrolment test's authenticator went with its page).
  // The fixtures come from this one enrolment and this one key, so the approval's signature can be checked from them.
  const intent = await enrolment(machineId);
  save("enrolment-as-created.json", { origin: base(), rp_id: intent.rp_id, enrolment: intent });
  await signedIn(page, `/approvals/enrol/${intent.enrolment_id}`);
  await expect(page.getByRole("heading", { level: 1, name: "Enroll a passkey for phone approval" })).toBeVisible();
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
  await page.setViewportSize({ width: 390, height: 844 });
  const c = (await call(read, "GET", `/v1/approval-enrolments/${intent.enrolment_id}`)).json.completion;
  save("enrolment-completion-as-posted.json", { origin: base(), rp_id: intent.rp_id, completion: c });
  const { credentials } = await cdp.send("WebAuthn.getCredentials", { authenticatorId });
  expect(credentials.map((x) => x.credentialId)).toContain(Buffer.from(c.credential_id, "base64url").toString("base64"));

  const hints = { rp_id: intent.rp_id, credential_ids: [c.credential_id] };
  const body = await upload({ machineId, hints });
  save("request-as-uploaded.json", { origin: base(), rp_id: intent.rp_id, request: body });
  expect(await stored(body.request_id)).toMatchObject(hints);
  await page.goto("/approvals");
  const card = page.getByRole("article", { name: `Request from ${machineId}` });
  await expect(card).toBeVisible();
  await card.locator(".cmd__end").scrollIntoViewIfNeeded();
  await expectApprovable(card);
  await card.getByRole("button", { name: "Approve with passkey" }).click();
  await expect(page.getByText(`Sent; waiting for ${machineId} to check it.`)).toBeVisible();
  await shot(page, "sent");

  const a = await stored(body.request_id);
  expect(a.state).toBe("approved");
  save("assertion-as-posted.json", { origin: base(), rp_id: intent.rp_id, request_id: body.request_id, assertion: a.assertion });
  note(
    "README.md",
    [
      "# Phone approval fixtures (one run, one enrolment, one key)",
      "",
      "Written by `web/e2e/approvals.spec.ts` (the approve test, Chromium, virtual authenticator) against the real server.",
      "",
      "- `enrolment-as-created.json`: the enrolment as the machine created it (`rp_id`, `reg_challenge`, `pop_challenge`).",
      "- `enrolment-completion-as-posted.json`: what the page posted to complete it: the new key (`public_key_spki`, `public_key_alg`), its `credential_id`, the registration's `client_data_json`, and the `proof` assertion over `pop_challenge`.",
      "- `request-as-uploaded.json`: the approval request as the machine uploaded it, with `rp_id` and `credential_ids` (the completion's `credential_id`).",
      "- `assertion-as-posted.json`: the assertion the page posted to approve that request, as the server stored it.",
      "",
      "To check the approval from these files alone: the signature in `assertion-as-posted.json` verifies with the completion's `public_key_spki` (algorithm `public_key_alg`) over `authenticator_data` followed by SHA-256(`client_data_json`), all base64url; `client_data_json` holds `type` webauthn.get, the request's `challenge` and the `origin`; the first 32 bytes of `authenticator_data` are SHA-256(`rp_id`). The proof in the completion verifies the same way over `pop_challenge`.",
      "",
    ].join("\n"),
  );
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
  await page.reload();
  const card2 = page.getByRole("article", { name: `Request from ${machineId}` });
  await card2.locator(".cmd__end").scrollIntoViewIfNeeded();
  await expectApprovable(card2);
  await card2.getByRole("button", { name: "Approve with passkey" }).click();
  await expect(page.getByText(`Sent; waiting for ${machineId} to check it.`)).toBeVisible();
  expect((await call(m2, "POST", `/v1/approvals/${second.request_id}/status`, { state: "rejected", check: "V5", at: iso(Date.now()) })).status).toBe(204);
  await expect(page.getByText(`${machineId} reported: rejected by the machine (check V5).`)).toBeVisible();
  await shot(page, "rejected");
  await page.setViewportSize({ width: 1280, height: 900 });
  await shot(page, "rejected");
}

test("approve: the page reads rp_id and credential_ids from the server, signs the request's own challenge and posts the raw assertion; the machine's status then shows", async ({ page, browserName }) => {
  test.skip(browserName !== "chromium", "WebKit has no virtual authenticator in Playwright: the ceremony is proven in Chromium only");
  test.setTimeout(120_000);
  await approveFlow(page, "M2");
});

// ---------------------------------------------------------------------------------------------------------------------
// The views (both engines; WebKit with the credentials double)

test("a pending card shows every field; a 1,024-character command with double and trailing spaces wraps at phone width, never scrolls sideways, and Approve waits for its end", async ({ page, context }) => {
  await credentialsDouble(context);
  await page.setViewportSize({ width: 390, height: 640 });
  const command = ("git push --force origin  feature-branch-name " + "x".repeat(60) + " ").repeat(20).slice(0, 1023) + " ";
  expect(command.length).toBe(1024);
  const body = await upload({ machineId: "Case-M", command });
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
  await expectApprovable(card);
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
  // The card must still be waiting on the page when the person taps, after the first answer is stored. No wake reaches the
  // page (the stream is blocked), and every read of the pending list after the first answer gets the list as it was before
  // it. Blocking the stream is not enough: the view reads the list again when it mounts, and a slow runner delivered that
  // read after the first answer, so the card was rightly finished (CI on main, WebKit). Every read after the page's first
  // is held until the first answer is stored, so the test always runs in that order.
  await page.route("**/v1/fleet-events/stream", (r) => r.abort());
  let reads = 0;
  const frozen: { before?: unknown } = {};
  let answered!: () => void;
  const firstAnswer = new Promise<void>((r) => (answered = r));
  await page.route(/\/v1\/approvals\?state=pending/, async (r) => {
    if (++reads > 1) await firstAnswer;
    const res = await r.fetch();
    await r.fulfill(frozen.before === undefined ? { response: res } : { response: res, json: frozen.before });
  });
  const posts: string[] = [];
  page.on("request", (r) => {
    if (r.method() === "POST" && r.url().includes("/v1/approvals/")) posts.push(r.url());
  });
  await signedIn(page, "/approvals");
  const card = page.getByRole("article", { name: "Request from M3" });
  await expect(card).toBeVisible();
  frozen.before = (await call(read, "GET", "/v1/approvals?state=pending&limit=100")).json;
  expect((await call(real.human, "POST", `/v1/approvals/${body.request_id}/deny`, { reason: "first answer" })).status).toBe(200);
  answered();
  await card.locator(".cmd__end").scrollIntoViewIfNeeded();
  await expectApprovable(card);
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
  // Re-read: it left pending. The card stays where it was, without buttons, until the person clears it.
  await expect(card.getByText("No longer waiting: it expired before anyone answered.")).toBeVisible({ timeout: 20_000 });
  await expect(card.getByRole("button")).toHaveCount(0);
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

  const mine = page.getByRole("article", { name: "Request from M5" });
  await expect(mine.getByText("No longer waiting: refused by a person.")).toBeVisible();
  await expect(mine.getByRole("button")).toHaveCount(0);
  await expect(nav.getByRole("link", { name: "Approvals", exact: true })).toBeVisible();
  await page.getByRole("button", { name: "Clear finished" }).click();
  await expect(mine).toHaveCount(0);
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
// What the person reads is what they sign: no card moves under the finger, nothing is cut off, nothing is reordered

/** Refuses every pending request, so a test starts with an empty list. */
async function clearPending() {
  const list = ((await call(read, "GET", "/v1/approvals?state=pending&limit=100")).json.approvals ?? []) as { request_id: string }[];
  for (const a of list) expect((await call(real.human, "POST", `/v1/approvals/${a.request_id}/deny`, {})).status).toBe(200);
}

/**
 * What holds a card's Approve: the gate's four values, the line under the buttons, and two seconds of what the gate reads
 * each frame (the buttons' place in the page, the scroll, the header, the banners, the live word, the countdown, and what
 * is drawn at the end mark), each distinct frame once with how many frames it lasted.
 */
async function gateReport(card: Locator): Promise<string> {
  // Nothing here waits for an element: a missing one is reported, not waited for.
  const values = (await card.locator(".approval__actions[data-gate]").evaluateAll((els) => els.map((e) => e.getAttribute("data-gate")))).join(" | ") || "no buttons";
  const why = (await card.locator("p[id$='-why']").allTextContents()).join(" | ");
  const frames = await card.evaluate(
    (el) =>
      new Promise<string[]>((done) => {
        const out: { k: string; n: number }[] = [];
        const until = performance.now() + 2000;
        const r = (e: Element | null) => (e ? e.getBoundingClientRect() : null);
        const f = (n: number) => Math.round(n * 100) / 100;
        let n = 0;
        const stop = setTimeout(() => done([...out.map((o) => `${o.n} frame(s): ${o.k}`), `stopped by the timer after ${n} frame(s)`]), 3000);
        const frame = () => {
          n++;
          try {
            step();
          } catch (e) {
            clearTimeout(stop);
            done([...out.map((o) => `${o.n} frame(s): ${o.k}`), `probe error: ${String(e)}`]);
            return;
          }
          if (performance.now() < until) requestAnimationFrame(frame);
          else {
            clearTimeout(stop);
            done(out.slice(0, 40).map((o) => `${o.n} frame(s): ${o.k}`));
          }
        };
        const step = () => {
          const c = r(el.querySelector(".approval__actions"));
          const end = r(el.querySelector(".cmd__end"));
          const ex = end ? end.left + Math.max(end.width, 1) / 2 : -1;
          const ey = end ? end.top + end.height / 2 : -1;
          const hit = end ? document.elementFromPoint(ex, ey) : null;
          const head = r(document.querySelector(".shell__header"));
          const nav = r(document.querySelector(".shell__nav"));
          const vv = window.visualViewport;
          const k = JSON.stringify({
            controls: c ? [f(c.left + scrollX), f(c.top + scrollY), f(c.width), f(c.height)] : null,
            scroll: [f(scrollX), f(scrollY)],
            inner: [innerWidth, innerHeight, document.documentElement.clientWidth, document.documentElement.clientHeight],
            vv: vv ? [f(vv.offsetLeft), f(vv.offsetTop), f(vv.width), f(vv.height)] : null,
            head: head ? [f(head.top), f(head.height)] : null,
            nav: nav ? [f(nav.top), f(nav.height)] : null,
            banners: [...document.querySelectorAll(".banner__text")].map((b) => b.textContent),
            live: document.querySelector(".live-indicator .live-word__now")?.textContent ?? null,
            fit: document.querySelector(".shell")?.getAttribute("data-fit") ?? null,
            countdown: (() => {
              const p = el.querySelector(".countdown");
              const b = r(p);
              return p && b ? [p.textContent, f(b.top + scrollY), f(b.height)] : null;
            })(),
            end: [f(ex), f(ey)],
            hit: hit ? `${hit.tagName.toLowerCase()}.${[...hit.classList].join(".")}${el.querySelector(".cmd")?.contains(hit) ? " (in the box)" : ""}` : null,
            visibility: document.visibilityState,
          });
          if (out.length > 0 && out[out.length - 1]!.k === k) out[out.length - 1]!.n++;
          else out.push({ k, n: 1 });
        };
        requestAnimationFrame(frame);
      }),
  );
  return [`gate: ${values}`, `why: ${why || "(none)"}`, ...frames].join("\n");
}

/** Approve on this card is enabled; if not, the failure says why (gateReport). */
async function expectApprovable(card: Locator, message?: string) {
  const approve = card.getByRole("button", { name: "Approve with passkey" });
  try {
    await expect(approve, message).toBeEnabled();
  } catch (e) {
    throw new Error(`${(e as Error).message}\n${await gateReport(card)}`);
  }
}

/** Scrolls the page so the command's end is in the middle of the free band between the shell's stuck bars: the header
 * and the bottom nav when they stick, the screen's edges when the shell is tight and they scroll with the page. */
const endInBand = (page: Page) =>
  page.evaluate(() => {
    const header = document.querySelector(".shell__header")!;
    const navEl = document.querySelector(".shell__nav")!;
    const head = header.getBoundingClientRect();
    const nav = navEl.getBoundingClientRect();
    const top = getComputedStyle(header).position === "sticky" ? head.bottom : 0;
    const bottom = getComputedStyle(navEl).position === "sticky" ? nav.top : document.documentElement.clientHeight;
    const e = document.querySelector(".cmd__end")!.getBoundingClientRect();
    window.scrollBy({ top: e.top + e.height / 2 - (top + bottom) / 2, behavior: "instant" });
    return { head: head.height, free: bottom - top, fit: document.querySelector(".shell")?.getAttribute("data-fit") ?? "" };
  });

/** What a watch of an armed card saw, every frame: frames whose gate is not settled, the buttons' places in the page,
 * the countdown's texts in order and how often it changed. */
type Watch = { frames: number; unsettled: string[]; places: string[]; ticks: string[]; updates: number };
type Watching = Watch & { stop: boolean; done?: (w: Watch) => void };

/** Starts the per-frame watch of an armed card; it runs until stopWatch, with no deadline of its own. */
const startWatch = (card: Locator) =>
  card.evaluate((el) => {
    const w: Watching = { frames: 0, unsettled: [], places: [], ticks: [], updates: 0, stop: false };
    (window as unknown as { __watch: Watching }).__watch = w;
    const row = el.querySelector(".approval__actions")!;
    const frame = () => {
      w.frames++;
      const g = row.getAttribute("data-gate") ?? "";
      if (!g.includes(" settled=true") && w.unsettled.length < 10) w.unsettled.push(`frame ${w.frames}: ${g}`);
      const r = row.getBoundingClientRect();
      const place = [r.left + scrollX, r.top + scrollY, r.width, r.height].map((n) => Math.round(n * 100) / 100).join(",");
      if (!w.places.includes(place)) w.places.push(place);
      const tick = el.querySelector(".countdown")?.textContent ?? "";
      if (w.ticks.length > 0 && w.ticks[w.ticks.length - 1] !== tick) w.updates++;
      if (w.ticks[w.ticks.length - 1] !== tick) w.ticks.push(tick);
      if (!w.stop) requestAnimationFrame(frame);
      else w.done?.({ frames: w.frames, unsettled: w.unsettled, places: w.places, ticks: w.ticks, updates: w.updates });
    };
    requestAnimationFrame(frame);
  });

/** Stops the watch after its next frame and returns what it saw. */
const stopWatch = (card: Locator) =>
  card.evaluate(
    () =>
      new Promise<Watch>((done) => {
        const w = (window as unknown as { __watch: Watching }).__watch;
        w.done = done;
        w.stop = true;
      }),
  );

/** Watches an armed card for `ms` of the page's time. */
async function watchArmed(card: Locator, ms: number): Promise<Watch> {
  await startWatch(card);
  await card.evaluate((_, span) => new Promise((r) => setTimeout(r, span)), ms);
  return stopWatch(card);
}

/** Watches an armed card until its countdown has changed `updates` times, however long the page takes to change it: a
 * slow machine only watches longer. The test's own timeout is the only bound, and a countdown that never changes fails
 * with this message. */
async function watchArmedThrough(card: Locator, updates: number, label: string): Promise<Watch> {
  await startWatch(card);
  await expect
    .poll(() => card.evaluate(() => (window as unknown as { __watch: Watching }).__watch.updates), {
      message: `${label}: the countdown changed ${updates} times while the armed card was watched`,
      timeout: 0,
    })
    .toBeGreaterThanOrEqual(updates);
  return stopWatch(card);
}

/** The button under a point, and the card it belongs to. */
const underPoint = (page: Page, x: number, y: number) =>
  page.evaluate(([px, py]) => {
    const b = document.elementFromPoint(px!, py!)?.closest("button");
    return b ? { text: b.textContent, disabled: b.disabled, card: b.closest("article")?.querySelector("h3")?.textContent ?? null } : null;
  }, [x, y]);
const signedChallenges = (page: Page) => page.evaluate(() => (window as unknown as { __webauthn: { kind: string; challenge: string }[] }).__webauthn.filter((c) => c.kind === "get").map((c) => c.challenge));

for (const run of [
  { name: "R1a phone, scrolled, scroll anchoring on", width: 390, height: 844, anchor: true },
  { name: "R1b phone, scrolled, no scroll anchoring (as Safari)", width: 390, height: 844, anchor: false },
  { name: "R1c desktop, no scroll", width: 1280, height: 1000, anchor: true },
]) {
  test(`a request that arrives while A is read is added below; A's Approve stays where it was, and a tap there approves A or nothing (${run.name})`, async ({ page, context }) => {
    await credentialsDouble(context);
    await clearPending();
    await page.setViewportSize({ width: run.width, height: run.height });
    const a = await upload({ machineId: "mach-A", command: "git push --force origin main" });
    await signedIn(page, "/approvals");
    if (!run.anchor) await page.evaluate(() => void (document.documentElement.style.overflowAnchor = "none"));
    const cardA = page.getByRole("article", { name: "Request from mach-A" });
    await cardA.locator(".cmd__end").scrollIntoViewIfNeeded();
    const approveA = cardA.getByRole("button", { name: "Approve with passkey" });
    await expectApprovable(cardA);
    const before = (await approveA.boundingBox())!;
    const x = before.x + before.width / 2;
    const y = before.y + before.height / 2;
    await page.mouse.move(x, y);
    const b = await upload({ machineId: "mach-B", command: "git push --force origin prod" });
    await expect(page.getByRole("article", { name: "Request from mach-B" })).toBeVisible();
    const after = (await approveA.boundingBox())!;
    expect({ x: after.x, y: after.y }).toEqual({ x: before.x, y: before.y });
    const under = await underPoint(page, x, y);
    expect(under === null || under.disabled || under.card === "Request from mach-A", JSON.stringify(under)).toBe(true);
    await page.mouse.click(x, y);
    if (under && !under.disabled) await expect(page.getByText("Sent; waiting for mach-A to check it.")).toBeVisible();
    else await page.waitForTimeout(500);
    expect((await stored(b.request_id)).state).toBe("pending");
    expect(["pending", "approved"]).toContain((await stored(a.request_id)).state);
    expect((await signedChallenges(page)).every((c) => c === a.challenge)).toBe(true);
    if (run.width === 390 && run.anchor) await shot(page, "arrival-below");
    await clearPending();
  });
}

test("R11: a card above A leaves; it stays in place, finished, and a tap at A's old place approves A or nothing, never the card below", async ({ page, context }) => {
  await credentialsDouble(context);
  await clearPending();
  await page.setViewportSize({ width: 1280, height: 1400 });
  const x0 = await upload({ machineId: "mach-X", command: "git push --force origin x" });
  const a = await upload({ machineId: "mach-A", command: "git push --force origin main" });
  const c = await upload({ machineId: "mach-C", command: "git push --force origin c" });
  await signedIn(page, "/approvals");
  const cardA = page.getByRole("article", { name: "Request from mach-A" });
  await cardA.locator(".cmd__end").scrollIntoViewIfNeeded();
  const approveA = cardA.getByRole("button", { name: "Approve with passkey" });
  await expectApprovable(cardA);
  const box = (await approveA.boundingBox())!;
  const x = box.x + box.width / 2;
  const y = box.y + box.height / 2;
  await page.mouse.move(x, y);
  expect((await call(real.human, "POST", `/v1/approvals/${x0.request_id}/deny`, {})).status).toBe(200);
  const cardX = page.getByRole("article", { name: "Request from mach-X" });
  await expect(cardX.getByText("No longer waiting: refused by a person.")).toBeVisible();
  // X lost its buttons and shrank, so A's Approve moved: it is off for a second (the backstop), then on again.
  const moved = (await approveA.boundingBox())!;
  expect(moved.y).toBeLessThan(box.y);
  await expect(approveA).toBeDisabled({ timeout: 300 });
  const under = await underPoint(page, x, y);
  expect(under === null || under.disabled || under.card === "Request from mach-A", JSON.stringify(under)).toBe(true);
  await page.mouse.click(x, y);
  if (under && !under.disabled) await expect(page.getByText("Sent; waiting for mach-A to check it.")).toBeVisible();
  else await page.waitForTimeout(500);
  expect((await stored(c.request_id)).state).toBe("pending");
  expect(["pending", "approved"]).toContain((await stored(a.request_id)).state);
  expect((await signedChallenges(page)).every((ch) => ch === a.challenge)).toBe(true);
  if ((await stored(a.request_id)).state === "pending") await expectApprovable(cardA);
  // The order is the order of arrival; the finished card is still first until it is cleared.
  const order = await page.locator("article h3").allTextContents();
  expect(order.slice(0, 3)).toEqual(["Request from mach-X", "Request from mach-A", "Request from mach-C"]);
  await shot(page, "finished");
  await page.getByRole("button", { name: "Clear finished" }).click();
  await expect(cardX).toHaveCount(0);
  await clearPending();
});

test("at 320, 360 and 390 px with the root font at 100, 150 and 200 %, in light and dark, the page is never wider than the screen, the whole command box is inside it, and Approve waits until the end was really visible (not under the bottom nav)", async ({ page, context }) => {
  test.setTimeout(600_000);
  await credentialsDouble(context);
  await clearPending();
  const spaced = ("git push --force origin  feature-branch-name " + "x".repeat(60) + " ").repeat(20).slice(0, 1023) + " ";
  const solid = ("git-push-force-origin-feature-branch-name-" + "y".repeat(60)).repeat(20).slice(0, 1024);
  for (const [kind, command] of [
    ["with spaces", spaced],
    ["without a space", solid],
  ] as const) {
    expect(command.length).toBe(1024);
    const body = await upload({ machineId: "Wide-M", command });
    for (const width of [320, 360, 390]) {
      for (const pct of [100, 150, 200]) {
        const label = `${kind}, ${width} px, font ${pct} %`;
        await page.setViewportSize({ width, height: 700 });
        await signedIn(page, "/approvals");
        await page.evaluate((p) => void (document.documentElement.style.fontSize = `${p}%`), pct);
        const card = page.getByRole("article", { name: "Request from Wide-M" });
        await expect(card).toBeVisible();
        const approve = card.getByRole("button", { name: "Approve with passkey" });
        for (const scheme of ["light", "dark"] as const) {
          await page.emulateMedia({ colorScheme: scheme });
          const m = await page.evaluate(() => {
            const de = document.documentElement;
            const b = document.querySelector(".cmd")!.getBoundingClientRect();
            return { over: de.scrollWidth - de.clientWidth, left: b.left, right: b.right, vw: de.clientWidth };
          });
          expect(m.over, `${label}, ${scheme}: page wider than the screen`).toBeLessThanOrEqual(0);
          expect(m.left, `${label}, ${scheme}: box starts off screen`).toBeGreaterThanOrEqual(0);
          expect(m.right, `${label}, ${scheme}: box ends off screen`).toBeLessThanOrEqual(m.vw);
          await expect(approve, `${label}, ${scheme}: Approve before the end was seen`).toBeDisabled();
        }
        await page.emulateMedia({ colorScheme: "light" });
        if (width === 320 && pct === 200 && kind === "with spaces") await shot(page, "pending-top-font200");
        // The end just under the bottom nav: on the screen, but covered. Approve stays off.
        const placed = await page.evaluate(() => {
          const end = document.querySelector(".cmd__end")!;
          const nav = document.querySelector(".shell__nav")!.getBoundingClientRect();
          const e0 = end.getBoundingClientRect();
          window.scrollBy({ top: e0.top - (nav.top + Math.min(8, nav.height / 2)), behavior: "instant" });
          const e = end.getBoundingClientRect();
          return { endMid: e.top + e.height / 2, navTop: nav.top, navBottom: nav.bottom };
        });
        expect(placed.endMid, `${label}: the end is under the nav`).toBeGreaterThanOrEqual(placed.navTop);
        expect(placed.endMid).toBeLessThanOrEqual(placed.navBottom);
        await page.waitForTimeout(1200);
        await expect(approve, `${label}: Approve with the end under the nav`).toBeDisabled();
        // In the middle of the free band between the sticky header and the bottom nav: seen, and armed a second later.
        const band = await endInBand(page);
        console.log(`band ${label}: shell ${band.fit}, header ${Math.round(band.head)} px, free ${Math.round(band.free)} px of 700`);
        await expectApprovable(card, `${label}: Approve once the end was seen`);
        if (width === 320 && pct === 200 && kind === "with spaces") await shot(page, "pending-end-font200");
      }
    }
    expect((await call(real.human, "POST", `/v1/approvals/${body.request_id}/deny`, {})).status).toBe(200);
  }
});

test("at 320, 360 and 390 px with the root font at 100, 150 and 200 %, an armed card stays armed through four changes of its countdown: nothing the page updates by itself moves its buttons", async ({ page, context }) => {
  test.setTimeout(300_000);
  await credentialsDouble(context);
  await clearPending();
  const body = await upload({ machineId: "Tick-M" });
  for (const width of [320, 360, 390]) {
    for (const pct of [100, 150, 200]) {
      const label = `${width} px, font ${pct} %`;
      await page.setViewportSize({ width, height: 700 });
      await signedIn(page, "/approvals");
      await page.evaluate((p) => void (document.documentElement.style.fontSize = `${p}%`), pct);
      const card = page.getByRole("article", { name: "Request from Tick-M" });
      await expect(card).toBeVisible();
      await endInBand(page);
      await expectApprovable(card, `${label}: armed`);
      // The watch spans four changes of the countdown, so "nothing the page updates by itself moves the buttons" is said of
      // real updates: it ends on them, not on a length of time, so a loaded machine only watches longer.
      const run = await watchArmedThrough(card, 4, label);
      console.log(`steady ${label}: ${run.frames} frames, ${run.updates} countdown changes, ${run.places.length} place(s)`);
      expect(run.unsettled, `${label}: frames with the buttons not settled\n${run.unsettled.length ? await gateReport(card) : ""}`).toEqual([]);
      expect(run.places, `${label}: the buttons' place in the page`).toHaveLength(1);
    }
  }
  expect((await call(real.human, "POST", `/v1/approvals/${body.request_id}/deny`, {})).status).toBe(200);
});

test("arming the buttons does not change their size: with the row only as wide as the disabled buttons need, Approve arms and stays armed", async ({ page, context }) => {
  await credentialsDouble(context);
  await clearPending();
  const body = await upload({ machineId: "Tight-M" });
  await page.setViewportSize({ width: 390, height: 844 });
  await signedIn(page, "/approvals");
  const card = page.getByRole("article", { name: "Request from Tight-M" });
  await expect(card.getByRole("button", { name: "Approve with passkey" })).toBeDisabled();
  // The row made exactly as wide as its disabled buttons and the gaps between them (through the CSSOM, which the CSP allows):
  // any growth of a button when it arms wraps the row, which the gate takes for a move.
  const tight = await card.evaluate((el) => {
    const row = el.querySelector<HTMLElement>(".approval__actions")!;
    const buttons = [...row.querySelectorAll("button")];
    const gap = parseFloat(getComputedStyle(row).columnGap) || 0;
    const need = buttons.reduce((w, b) => w + b.getBoundingClientRect().width, 0) + gap * (buttons.length - 1);
    row.style.width = `${Math.ceil(need * 100) / 100 + 0.25}px`;
    return { need, height: row.getBoundingClientRect().height, button: buttons[0]!.getBoundingClientRect().height };
  });
  expect(tight.height, "the disabled buttons on one line").toBe(tight.button);
  await card.locator(".cmd__end").scrollIntoViewIfNeeded();
  await endInBand(page);
  await expectApprovable(card, "Approve in a row only as wide as the disabled buttons");
  const run = await watchArmed(card, 2000);
  expect(run.unsettled, `frames with the buttons not settled\n${run.unsettled.length ? await gateReport(card) : ""}`).toEqual([]);
  expect(run.places, "the buttons' place in the page").toHaveLength(1);
  expect((await call(real.human, "POST", `/v1/approvals/${body.request_id}/deny`, {})).status).toBe(200);
});

test("with the shell tight at 320 px / 200 % (the header scrolls away, the nav shows glyphs only), Approve arms once the end was seen, and measuring the fit again does not move the armed buttons (the height to and fro within and across the threshold); a header that really grows moves them, and the gate disarms until they settle", async ({ page, context }) => {
  test.setTimeout(120_000);
  await credentialsDouble(context);
  await clearPending();
  const body = await upload({ machineId: "Fit-M" });
  await page.setViewportSize({ width: 320, height: 700 });
  await signedIn(page, "/approvals");
  await page.evaluate(() => void (document.documentElement.style.fontSize = "200%"));
  const card = page.getByRole("article", { name: "Request from Fit-M" });
  await expect(card).toBeVisible();
  const shell = page.locator(".shell");
  await expect(shell).toHaveAttribute("data-fit", "tight");
  expect(await page.locator(".shell__header").evaluate((e) => getComputedStyle(e).position), "the header scrolls with the page").toBe("static");
  const labels = await page.locator(".shell__nav .nav__label").evaluateAll((els) => els.map((e) => e.getBoundingClientRect().width));
  expect(labels.length, "the nav's labels").toBeGreaterThan(0);
  expect(labels.every((w) => w <= 1), `the nav shows glyphs only: label widths ${labels.join(", ")}`).toBe(true);
  const approve = card.getByRole("button", { name: "Approve with passkey" });
  await expect(approve, "Approve before the end was seen").toBeDisabled();
  await endInBand(page);
  await expectApprovable(card, "Approve with the shell tight");
  const fits: string[] = [];
  // The watch spans every resize: it starts before the first and stops after the last fit was read.
  await startWatch(card);
  // Within the hysteresis the fit stays; at 1,600 px it is roomy (the header sticks again), and back at 700 tight. Half a
  // second gives a wrong flip time to show; a fit that must change is waited for, so a slow page cannot fail it.
  for (const [height, want] of [[690, "tight"], [710, "tight"], [700, "tight"], [1600, "roomy"], [700, "tight"]] as const) {
    await page.setViewportSize({ width: 320, height });
    await page.waitForTimeout(500);
    await expect(shell, `the fit at ${height} px`).toHaveAttribute("data-fit", want);
    fits.push(`${height}: ${await shell.getAttribute("data-fit")}`);
  }
  const run = await stopWatch(card);
  console.log(`tight shell, re-measured: ${fits.join("; ")}; ${run.frames} frames, ${run.places.length} place(s)`);
  expect(run.unsettled, `frames with the buttons not settled\n${run.unsettled.length ? await gateReport(card) : ""}`).toEqual([]);
  expect(run.places, "the buttons' place in the page").toHaveLength(1);
  // The live word cannot grow the header (its width is reserved: shell-fit.spec.ts). A header that does grow (40 px, through
  // the CSSOM) moves everything below it: the gate disarms, and arms again once the buttons have been still for SETTLE_MS.
  await page.locator(".shell__header").evaluate((e) => void setTimeout(() => ((e as HTMLElement).style.paddingBottom = "40px"), 500));
  const grown = await watchArmed(card, 2500);
  expect(grown.places, "the buttons moved with the header").toHaveLength(2);
  expect(grown.unsettled.length, "the gate disarmed while they moved").toBeGreaterThan(0);
  await expectApprovable(card, "Approve again once the buttons settled");
  await approve.click();
  await expect(page.getByText("Sent; waiting for Fit-M to check it.")).toBeVisible();
  expect(await signedChallenges(page)).toEqual([body.challenge]);
  await clearPending();
});

// A wide font with tall lines, a stand-in for other fonts (as in shell-fit.spec.ts). On CI one size;
// COCKPIT_E2E_APPROVALS_WIDE=1 runs every size (slow, a local check).
const APPROVALS_WIDE = process.env.COCKPIT_E2E_APPROVALS_WIDE === "1";
test("in a wide font with tall lines, the Approvals view is never wider than the screen, pending or empty, and Approve can be armed and pressed", async ({ page, context }) => {
  test.setTimeout(APPROVALS_WIDE ? 1_800_000 : 120_000);
  await credentialsDouble(context);
  const sizes: [number, number, number][] = [];
  for (const height of APPROVALS_WIDE ? [700, 560] : [700])
    for (const width of APPROVALS_WIDE ? [320, 360, 390] : [320]) for (const pct of APPROVALS_WIDE ? [100, 150, 200] : [200]) sizes.push([width, height, pct]);
  const open = async (width: number, height: number, pct: number) => {
    await page.setViewportSize({ width, height });
    await signedIn(page, "/approvals");
    await page.evaluate((p) => {
      const de = document.documentElement;
      de.style.fontSize = `${p}%`;
      de.style.setProperty("--font-sans", '"Courier New", monospace');
      de.style.letterSpacing = "0.1em";
      de.style.lineHeight = "3";
    }, pct);
  };
  const over = () => page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth);
  const command = ("git push --force origin  feature-branch-name " + "x".repeat(60) + " ").repeat(20).slice(0, 1023) + " ";
  let n = 0;
  for (const [width, height, pct] of sizes) {
    const label = `wide font, ${width}×${height}, font ${pct} %`;
    await clearPending();
    await open(width, height, pct);
    await expect(page.getByText("No request is waiting."), `${label}, empty`).toBeVisible();
    expect.soft(await over(), `${label}, empty: wider than the screen`).toBeLessThanOrEqual(0);
    const machineId = `Font-${++n}`;
    const body = await upload({ machineId, command });
    await open(width, height, pct);
    const card = page.getByRole("article", { name: `Request from ${machineId}` });
    await expect(card, `${label}, pending`).toBeVisible();
    expect.soft(await over(), `${label}, pending: wider than the screen`).toBeLessThanOrEqual(0);
    const box = await page.evaluate(() => {
      const b = document.querySelector(".cmd")!.getBoundingClientRect();
      return { left: b.left, right: b.right, vw: document.documentElement.clientWidth };
    });
    expect.soft(box.left >= 0 && box.right <= box.vw, `${label}: the command box inside the screen ${JSON.stringify(box)}`).toBe(true);
    const approve = card.getByRole("button", { name: "Approve with passkey" });
    await expect.soft(approve, `${label}: Approve before the end was seen`).toBeDisabled();
    const band = await endInBand(page);
    console.log(`${label}: shell ${band.fit}, header ${Math.round(band.head)} px, free ${Math.round(band.free)} px`);
    await expectApprovable(card, `${label}: Approve once the end was seen`);
    await approve.click();
    await expect(page.getByText(`Sent; waiting for ${machineId} to check it.`), `${label}: pressed`).toBeVisible();
    expect.soft((await signedChallenges(page)).at(-1), `${label}: the request's own challenge signed`).toBe(body.challenge);
  }
  await clearPending();
});

test("on a right-to-left page the command, the approval code and the machine id are drawn left to right and are not translated", async ({ page, context }) => {
  await credentialsDouble(context);
  await clearPending();
  const commands = ["./deploy.sh --prod", "--force git push", "100 > 50", "git push origin :main &"];
  for (const [i, command] of commands.entries()) await upload({ machineId: `rtl-${i}`, command });
  await signedIn(page, "/approvals");
  await page.evaluate(() => document.documentElement.setAttribute("dir", "rtl"));
  for (const [i, command] of commands.entries()) {
    const card = page.getByRole("article", { name: `Request from rtl-${i}` });
    const drawn = await card.locator(".cmd__text").evaluate((code) => {
      // The x of each character as drawn, in the order of the text: left to right means increasing x.
      const xs: number[] = [];
      const walker = document.createTreeWalker(code, NodeFilter.SHOW_TEXT);
      for (let n = walker.nextNode(); n; n = walker.nextNode()) {
        for (let k = 0; k < (n.textContent ?? "").length; k++) {
          const r = document.createRange();
          r.setStart(n, k);
          r.setEnd(n, k + 1);
          xs.push(r.getBoundingClientRect().left);
        }
      }
      return { direction: getComputedStyle(code).direction, increasing: xs.every((x, k) => k === 0 || x > xs[k - 1]!) };
    });
    expect(drawn, command).toEqual({ direction: "ltr", increasing: true });
    for (const sel of [".cmd", ".approval__code", ".approval__machine-id"]) {
      await expect(card.locator(sel).first()).toHaveAttribute("dir", "ltr");
      await expect(card.locator(sel).first()).toHaveAttribute("translate", "no");
    }
  }
  await clearPending();
});

// ---------------------------------------------------------------------------------------------------------------------
// The enrolment page's other states, and the deep link through sign-in

test("an enrolment that is expired by the page's count, or unknown, gets a plain page and no prompt", async ({ page, context }) => {
  test.setTimeout(60_000);
  await credentialsDouble(context);
  const intent = await enrolment("M7", 4);
  await signedIn(page, `/approvals/enrol/${intent.enrolment_id}`);
  await expect(page.getByRole("button", { name: /Step 1 of 2/ })).toBeVisible();
  await expect(page.getByRole("heading", { level: 1, name: "This link has run out" })).toBeVisible({ timeout: 15_000 });
  await expect(page.getByRole("button", { name: /Step 1/ })).toHaveCount(0);
  await page.reload();
  await expect(page.getByRole("heading", { level: 1, name: "This link has run out" })).toBeVisible();
  await page.goto(`/approvals/enrol/${hex(16)}`);
  await expect(page.getByRole("heading", { level: 1, name: "This link is not known here" })).toBeVisible();
});

test("the enrolment link works as a deep link through sign-in", async ({ browser }) => {
  const intent = await enrolment("M8");
  const ctx = await browser.newContext({ ignoreHTTPSErrors: true, baseURL: base() });
  const page = await ctx.newPage();
  await page.goto(`/approvals/enrol/${intent.enrolment_id}`);
  await expect(page.getByRole("heading", { level: 1, name: "Sign in" })).toBeVisible();
  await page.getByLabel("Login secret").fill(real.loginSecret);
  await page.getByRole("button", { name: "Continue" }).click();
  await expect(page.getByRole("heading", { level: 1, name: "Enroll a passkey for phone approval" })).toBeVisible();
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
    // The installed app starts at /approvals (manifest.json start_url), so a server without approvals sends it to its
    // default view rather than Not Found (webpush.spec.ts); the other approvals paths stay Not Found.
    await page.goto("/approvals");
    await expect(page.getByRole("heading", { level: 1, name: /Fleet/ })).toBeVisible();
    expect(new URL(page.url()).pathname).toBe("/fleet");
    await page.goto(`/approvals/enrol/${hex(16)}`);
    await expect(page.getByRole("heading", { level: 1, name: "Page not found" })).toBeVisible();
    expect(asked).toEqual([]);
    await ctx.close();
  } finally {
    await off.stop();
  }
});
