import { screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { FakeEventSource, mockNetwork, type Call, type Reply } from "../../tests/network";
import { FULL_META, metaWith } from "../../tests/fixtures";
import { renderApp } from "../../tests/render";
import { exampleEnrolment } from "../../tests/approvalsFixtures";
import { installFakeWebauthn } from "../../tests/fakeWebauthn";
import { enrolmentCode, fromBase64url, keyFingerprint } from "../approvals/bytes";
import type { Enrolment } from "../generated/cockpitapi";

const META = metaWith([...(FULL_META.capabilities ?? []), "approvals"]);
const ID = "fedcba9876543210fedcba9876543210";
const PATH = `/approvals/enrol/${ID}`;

function server(e: Enrolment | null, complete?: (c: Call) => Reply) {
  return mockNetwork({
    "GET /v1/meta": { json: META },
    "GET /v1/fleet/nodes": { json: { nodes: [] } },
    "GET /v1/fleet-events/stream": { status: 404 },
    "GET /v1/approvals": { json: { approvals: [] } },
    [`GET /v1/approval-enrolments/${ID}`]: () => (e ? { json: e } : { status: 404, json: { error: "not found" } }),
    [`POST /v1/approval-enrolments/${ID}/complete`]: complete ?? ((c) => ({ json: { ...e, state: "completed", completion: JSON.parse(c.body!) } })),
  });
}

let wa: ReturnType<typeof installFakeWebauthn>;
beforeEach(() => {
  FakeEventSource.reset();
  wa = installFakeWebauthn();
});
afterEach(() => vi.unstubAllGlobals());

async function runCeremony() {
  await userEvent.click(await screen.findByRole("button", { name: /Step 1 of 2: create a passkey/ }));
  await userEvent.click(await screen.findByRole("button", { name: /Step 2 of 2: confirm the new passkey/ }));
}

describe("the enrolment page", () => {
  it("registers with the enrolment's RP ID and challenge, proves over the proof challenge, posts the completion, then shows the code and fingerprint of that key", async () => {
    const e = exampleEnrolment();
    const net = server(e);
    renderApp(PATH);
    expect(await screen.findByText("M1")).toBeInTheDocument();
    expect(screen.getByText("workstation-a")).toBeInTheDocument();
    await runCeremony();
    const spki = new Uint8Array([0x30, 0x59, 1, 2, 3]);
    const code = await enrolmentCode(fromBase64url(e.reg_challenge)!, spki);
    expect(await screen.findByText(code)).toBeInTheDocument();
    expect(screen.getByText(await keyFingerprint(spki))).toBeInTheDocument();
    expect(screen.getByText(/Type yes only if every group is the same/)).toBeInTheDocument();

    const create = (wa.create.mock.calls[0]![0] as CredentialCreationOptions).publicKey!;
    expect(create.rp.id).toBe("cockpit.example.test");
    expect(Array.from(new Uint8Array(create.challenge as ArrayBuffer))).toEqual(new Array(32).fill(8));
    expect(create.pubKeyCredParams.map((p) => p.alg)).toEqual([-7, -8, -257]);
    expect(create.authenticatorSelection?.userVerification).toBe("required");
    expect(create.attestation).toBe("none");
    const get = (wa.get.mock.calls[0]![0] as CredentialRequestOptions).publicKey!;
    expect(Array.from(new Uint8Array(get.challenge as ArrayBuffer))).toEqual(new Array(32).fill(9));
    expect(get.rpId).toBe("cockpit.example.test");
    expect(get.userVerification).toBe("required");

    const body = JSON.parse(net.calls.find((c) => c.method === "POST")!.body!);
    expect(body).toEqual({
      client_data_json: "Cww",
      credential_id: "CQkJ",
      proof: { authenticator_data: "AQID", client_data_json: "BAUG", credential_id: "CQkJ", signature: "Bwg" },
      public_key_alg: -7,
      public_key_spki: "MFkBAgM",
      transports: ["internal"],
    });
    // The enrolment is read once.
    expect(net.count("GET", `/v1/approval-enrolments/${ID}`)).toBe(1);
  });

  it("on 409 because another key completed it first shows no code and tells the person to answer no", async () => {
    const e = exampleEnrolment();
    let n = 0;
    const net = mockNetwork({
      "GET /v1/meta": { json: META },
      "GET /v1/fleet/nodes": { json: { nodes: [] } },
      "GET /v1/fleet-events/stream": { status: 404 },
      "GET /v1/approvals": { json: { approvals: [] } },
      [`GET /v1/approval-enrolments/${ID}`]: () =>
        n++ === 0 ? { json: e } : { json: { ...e, state: "completed", completion: { public_key_spki: "b3RoZXI", credential_id: "AQ", client_data_json: "AQ", public_key_alg: -7, transports: [], proof: {} } } },
      [`POST /v1/approval-enrolments/${ID}/complete`]: { status: 409, json: { error: "not open" } },
    });
    renderApp(PATH);
    await runCeremony();
    expect(await screen.findByRole("heading", { name: "Another key was registered for this enrolment" })).toBeInTheDocument();
    expect(screen.getByText(/Answer no at the terminal/)).toBeInTheDocument();
    expect(screen.queryByText(/enrolment code/i)).toBeNull();
    expect(net.count("POST", `/v1/approval-enrolments/${ID}/complete`)).toBe(1);
  });

  it("posts nothing when the browser gives no public key", async () => {
    const net = server(exampleEnrolment());
    wa.nextKey(null, -7);
    renderApp(PATH);
    await userEvent.click(await screen.findByRole("button", { name: /Step 1 of 2/ }));
    expect(await screen.findByRole("alert")).toHaveTextContent(/did not give the new passkey's public key/);
    expect(net.calls.filter((c) => c.method === "POST")).toEqual([]);
  });

  it("posts nothing for an algorithm the contract does not list", async () => {
    const net = server(exampleEnrolment());
    wa.nextKey(new Uint8Array([1, 2]).buffer, -36);
    renderApp(PATH);
    await userEvent.click(await screen.findByRole("button", { name: /Step 1 of 2/ }));
    expect(await screen.findByRole("alert")).toHaveTextContent(/algorithm \(-36\)/);
    expect(net.calls.filter((c) => c.method === "POST")).toEqual([]);
  });

  it.each([
    ["expired", exampleEnrolment({ state: "expired" }), "This enrolment has expired"],
    ["completed", exampleEnrolment({ state: "completed" }), "This enrolment is already completed"],
    ["open but past its time by the page's count", exampleEnrolment({ expires_at: new Date(Date.now() - 1000).toISOString() }), "This enrolment has expired"],
    ["unknown", null, "No such enrolment"],
  ])("an enrolment that is %s gets a plain page and no prompt", async (_, e, title) => {
    server(e);
    renderApp(PATH);
    expect(await screen.findByRole("heading", { level: 1, name: title })).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /Step 1/ })).toBeNull();
    expect(wa.create).not.toHaveBeenCalled();
  });

  it("a link that is not an enrolment id makes no request", async () => {
    const net = server(exampleEnrolment());
    renderApp("/approvals/enrol/not-an-id");
    expect(await screen.findByRole("heading", { level: 1, name: "No such enrolment" })).toBeInTheDocument();
    expect(net.calls.filter((c) => c.url.startsWith("/v1/approval-enrolments"))).toEqual([]);
  });
});
