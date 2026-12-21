import { act, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { FakeEventSource, mockNetwork, type Call, type Reply } from "../../tests/network";
import { FULL_META, metaWith } from "../../tests/fixtures";
import { renderApp } from "../../tests/render";
import { exampleApproval } from "../../tests/approvalsFixtures";
import { installFakeIntersection, installFakeWebauthn } from "../../tests/fakeWebauthn";
import type { Approval } from "../generated/cockpitapi";

const META = metaWith([...(FULL_META.capabilities ?? []), "approvals"]);
const param = (c: Call, k: string) => new URL(c.url, "http://x").searchParams.get(k);
const approvalCalls = (calls: Call[]) => calls.filter((c) => c.url.startsWith("/v1/approval"));

/** A fake approvals server: pending and decided lists from `rows`, one request by id, approve and deny as given. */
function server(rows: Approval[], extra: Record<string, Reply | ((c: Call) => Reply)> = {}) {
  const net = mockNetwork(
    {
      "GET /v1/meta": { json: META },
      "GET /v1/fleet/nodes": { json: { nodes: [{ machine_id: "M1", label: "one", last_seen: new Date(Date.now() - 120_000).toISOString() }] } },
      "GET /v1/fleet-events/stream": { status: 404 },
      ...extra,
    },
    (c) => {
      const path = c.url.split("?")[0]!;
      if (c.method === "GET" && path === "/v1/approvals") {
        const st = param(c, "state");
        return { json: { approvals: rows.filter((a) => (st === "pending" ? a.state === "pending" : a.state !== "pending")) } };
      }
      const m = /^\/v1\/approvals\/([0-9a-f]+)$/.exec(path);
      if (c.method === "GET" && m) {
        const a = rows.find((r) => r.request_id === m[1]);
        return a ? { json: a } : { status: 404, json: { error: "not found" } };
      }
      return undefined;
    },
  );
  return net;
}

let io: ReturnType<typeof installFakeIntersection>;
let wa: ReturnType<typeof installFakeWebauthn>;
beforeEach(() => {
  FakeEventSource.reset();
  io = installFakeIntersection();
  wa = installFakeWebauthn();
});
afterEach(() => {
  vi.unstubAllGlobals();
  window.localStorage.clear();
});

const approveButton = () => screen.getByRole("button", { name: /Approve with passkey/ });

describe("without the capability", () => {
  it("shows no nav item, serves no route and makes no approvals request", async () => {
    const net = server([exampleApproval()], { "GET /v1/meta": { json: FULL_META } });
    renderApp("/fleet");
    await screen.findByRole("heading", { level: 1, name: /Fleet/ });
    expect(screen.queryByRole("link", { name: /Approvals/ })).toBeNull();
    act(() => window.history.pushState({}, "", "/approvals"));
    renderApp("/approvals/enrol/fedcba9876543210fedcba9876543210");
    expect(await screen.findAllByRole("heading", { name: "Page not found" })).not.toHaveLength(0);
    expect(approvalCalls(net.calls)).toEqual([]);
  });
});

describe("a pending request", () => {
  it("shows every field: machine id as stored, last seen, repository, folder, harness, session, rules, the whole command, its length and the code", async () => {
    server([exampleApproval()]);
    renderApp("/approvals");
    const card = await screen.findByRole("article", { name: "Request from M1" });
    const c = within(card);
    expect(c.getByText("M1")).toBeInTheDocument();
    expect(await c.findByText(/last seen/)).toBeInTheDocument();
    expect(c.getByText("example-repo")).toBeInTheDocument();
    expect(c.getByText("web/src")).toBeInTheDocument();
    expect(c.getByText("claude")).toBeInTheDocument();
    expect(c.getByText("abcd1234")).toBeInTheDocument();
    expect(c.getByText("force push")).toBeInTheDocument();
    expect(c.getByRole("group", { name: "The whole command" })).toHaveTextContent("git push --force origin feature");
    expect(c.getByText("31 characters")).toBeInTheDocument();
    expect(c.getByText("1a2b3c4d")).toBeInTheDocument();
    expect(c.getByText(/Compare it with the code the terminal printed/)).toBeInTheDocument();
    expect(c.getByText((_, el) => !!el?.classList.contains("countdown") && /^Expires in [45]:\d\d$/.test(el.textContent ?? ""))).toBeInTheDocument();
  });

  it("keeps every space as a space for a reader and a copy, and marks each one", async () => {
    const text = "echo  a b ";
    server([exampleApproval({ command_text: text })]);
    renderApp("/approvals");
    const box = await screen.findByRole("group", { name: "The whole command" });
    expect(box.textContent).toBe(text);
    expect(box.querySelectorAll(".cmd__sp")).toHaveLength(4);
  });

  it("enables Approve only once the end of the command was on screen", async () => {
    server([exampleApproval()]);
    renderApp("/approvals");
    await screen.findByRole("article", { name: "Request from M1" });
    expect(approveButton()).toBeDisabled();
    expect(screen.getByText(/Approve is enabled once its end has been on screen/)).toBeInTheDocument();
    act(() => io.showAll());
    expect(approveButton()).toBeEnabled();
    expect(screen.getByRole("button", { name: "Refuse" })).toBeEnabled();
  });

  it("an admin upload says it is not from an enrolled machine and has no Approve at all", async () => {
    server([exampleApproval({ uploader: "admin" })]);
    renderApp("/approvals");
    const card = await screen.findByRole("article", { name: "Request from M1" });
    act(() => io.showAll());
    expect(within(card).getByText("admin upload: not from an enrolled machine")).toBeInTheDocument();
    expect(within(card).queryByRole("button", { name: /Approve/ })).toBeNull();
    expect(within(card).getByRole("button", { name: "Refuse" })).toBeEnabled();
  });

  it("a request stored before contract 1.10 (no passkey ids) has no Approve, says so in one line, and can be refused", async () => {
    server([exampleApproval({ rp_id: "", credential_ids: [] })]);
    renderApp("/approvals");
    const card = await screen.findByRole("article", { name: "Request from M1" });
    act(() => io.showAll());
    expect(within(card).queryByRole("button", { name: /Approve/ })).toBeNull();
    expect(within(card).getByText("This request carries no passkey ids, so it cannot be approved here. You can refuse it.")).toBeInTheDocument();
    expect(within(card).getByRole("button", { name: "Refuse" })).toBeEnabled();
  });

  it("a command with a character outside printable ASCII cannot be approved, and says so", async () => {
    server([exampleApproval({ command_text: "git push origin main\u202e" })]);
    renderApp("/approvals");
    await screen.findByRole("article", { name: "Request from M1" });
    act(() => io.showAll());
    expect(approveButton()).toBeDisabled();
    expect(screen.getByText(/outside printable ASCII/)).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Refuse" })).toBeEnabled();
  });

  it("renders hostile text in every field as text", async () => {
    const evil = "<img src=x onerror=alert(1)>";
    server([
      exampleApproval({ machine_id: evil, repo_name: evil, folder: evil, harness: evil, session_hint: evil, command_text: evil, approval_code: evil, rules: [{ rule_id: evil, words: evil }] }),
      exampleApproval({ request_id: "f".repeat(32), state: "denied", reason: `${evil}�‮`, decided_at: new Date().toISOString() }),
    ]);
    const { container } = renderApp("/approvals");
    await screen.findByRole("heading", { name: "Decided" });
    await screen.findAllByText(evil);
    expect(container.querySelector("img")).toBeNull();
    expect(await screen.findByText(/�/)).toBeInTheDocument();
  });
});

describe("approve", () => {
  it("passes the request's challenge, RP ID and credential ids, requires user verification, and posts the raw assertion with no Authorization header", async () => {
    const a = exampleApproval();
    const net = server([a], {
      "POST /v1/approvals/0123456789abcdef0123456789abcdef/approve": (c) => {
        a.state = "approved";
        a.assertion = JSON.parse(c.body!);
        return { json: a };
      },
    });
    renderApp("/approvals");
    await screen.findByRole("article", { name: "Request from M1" });
    act(() => io.showAll());
    await userEvent.click(approveButton());
    expect(await screen.findByText("Sent; waiting for M1 to check it.")).toBeInTheDocument();
    const opts = wa.get.mock.calls[0]![0] as CredentialRequestOptions;
    const pk = opts.publicKey!;
    expect(Array.from(new Uint8Array(pk.challenge as ArrayBuffer))).toEqual(new Array(32).fill(7));
    expect(pk.rpId).toBe("cockpit.example.test");
    expect(pk.userVerification).toBe("required");
    expect(pk.allowCredentials!.map((c) => [c.type, Array.from(new Uint8Array(c.id as ArrayBuffer))])).toEqual([
      ["public-key", new Array(16).fill(1)],
      ["public-key", new Array(16).fill(2)],
    ]);
    const post = net.calls.find((c) => c.method === "POST")!;
    expect(JSON.parse(post.body!)).toEqual({ authenticator_data: "AQID", client_data_json: "BAUG", credential_id: "CQkJ", signature: "Bwg" });
    expect(Object.keys(post.headers).map((h) => h.toLowerCase())).not.toContain("authorization");
  });

  it("after a 409 reads the request and shows the stored state, and never sends again", async () => {
    const a = exampleApproval();
    const net = server([a], {
      "POST /v1/approvals/0123456789abcdef0123456789abcdef/approve": () => {
        a.state = "denied";
        a.reason = "not now";
        return { status: 409, json: { error: "already decided" } };
      },
    });
    renderApp("/approvals");
    await screen.findByRole("article", { name: "Request from M1" });
    act(() => io.showAll());
    await userEvent.click(approveButton());
    expect(await screen.findByText("Already answered: refused by a person.")).toBeInTheDocument();
    expect(net.count("POST", "/v1/approvals/0123456789abcdef0123456789abcdef/approve")).toBe(1);
  });

  it("a cancelled passkey prompt leaves the card as it was, with one plain line, and sends nothing", async () => {
    const net = server([exampleApproval()]);
    wa.failNextGet("NotAllowedError");
    renderApp("/approvals");
    await screen.findByRole("article", { name: "Request from M1" });
    act(() => io.showAll());
    await userEvent.click(approveButton());
    expect(await screen.findByRole("alert")).toHaveTextContent(/closed or timed out, or none of this machine's passkeys is on this device. Nothing was sent./);
    expect(approveButton()).toBeEnabled();
    expect(net.calls.filter((c) => c.method === "POST")).toEqual([]);
  });

  it("shows what the machine reported once its status arrives (a wake carries the id only)", async () => {
    const a = exampleApproval();
    server([a], {
      "POST /v1/approvals/0123456789abcdef0123456789abcdef/approve": (c) => {
        a.state = "approved";
        a.assertion = JSON.parse(c.body!);
        return { json: a };
      },
    });
    renderApp("/approvals");
    await screen.findByRole("article", { name: "Request from M1" });
    act(() => io.showAll());
    await userEvent.click(approveButton());
    await screen.findByText("Sent; waiting for M1 to check it.");
    a.state = "rejected";
    a.machine_status = [{ state: "rejected", check: "V6", at: "2026-01-01T00:00:00Z" }];
    await waitFor(() => expect(FakeEventSource.last).toBeDefined());
    act(() => FakeEventSource.last!.emit("approvals", JSON.stringify({ type: "approvals", id: a.request_id })));
    expect(await screen.findByText("M1 reported: rejected by the machine (check V6).")).toBeInTheDocument();
  });
});

describe("refuse", () => {
  it("is always enabled, takes an optional reason within the limit, and posts it", async () => {
    const a = exampleApproval();
    const net = server([a], {
      "POST /v1/approvals/0123456789abcdef0123456789abcdef/deny": (c) => {
        a.state = "denied";
        a.reason = JSON.parse(c.body!).reason;
        return { json: a };
      },
    });
    renderApp("/approvals");
    await screen.findByRole("article", { name: "Request from M1" });
    await userEvent.click(screen.getByRole("button", { name: "Refuse" }));
    await userEvent.type(screen.getByLabelText("Reason (optional)"), "wrong branch");
    await userEvent.click(screen.getByRole("button", { name: "Refuse this request" }));
    expect(await screen.findByText("Refused.")).toBeInTheDocument();
    expect(JSON.parse(net.calls.find((c) => c.method === "POST")!.body!)).toEqual({ reason: "wrong branch" });
  });

  it("with no reason sends {}", async () => {
    const a = exampleApproval();
    const net = server([a], { "POST /v1/approvals/0123456789abcdef0123456789abcdef/deny": () => ((a.state = "denied"), { json: a }) });
    renderApp("/approvals");
    await screen.findByRole("article", { name: "Request from M1" });
    await userEvent.click(screen.getByRole("button", { name: "Refuse" }));
    await userEvent.click(screen.getByRole("button", { name: "Refuse this request" }));
    await screen.findByText("Refused.");
    expect(net.calls.find((c) => c.method === "POST")!.body).toBe("{}");
  });
  it("after a 409 says another answer was first, even when that answer was a refusal too, and never sends again", async () => {
    const a = exampleApproval();
    const net = server([a], {
      "POST /v1/approvals/0123456789abcdef0123456789abcdef/deny": () => {
        a.state = "denied";
        a.reason = "someone else";
        return { status: 409, json: { error: "already decided" } };
      },
    });
    renderApp("/approvals");
    await screen.findByRole("article", { name: "Request from M1" });
    await userEvent.click(screen.getByRole("button", { name: "Refuse" }));
    await userEvent.click(screen.getByRole("button", { name: "Refuse this request" }));
    expect(await screen.findByText("Already answered: refused by a person.")).toBeInTheDocument();
    expect(screen.queryByText("Refused.")).toBeNull();
    expect(net.count("POST", "/v1/approvals/0123456789abcdef0123456789abcdef/deny")).toBe(1);
  });
});

describe("expiry by the page's own count", () => {
  it("counts down from the earlier time and reads the request again when the count ends", async () => {
    const a = exampleApproval({ expires_at: new Date(Date.now() + 1_500).toISOString() });
    const net = server([a]);
    renderApp("/approvals");
    await screen.findByRole("article", { name: "Request from M1" });
    act(() => io.showAll());
    const pendingReads = () => net.calls.filter((c) => c.url.startsWith("/v1/approvals?") && param(c, "state") === "pending").length;
    const before = pendingReads();
    a.state = "expired";
    await waitFor(() => expect(pendingReads()).toBeGreaterThan(before), { timeout: 4000 });
    expect(await screen.findByText("expired before anyone answered")).toBeInTheDocument();
  });
});

describe("the nav dot", () => {
  it("shows a dot, never a count, while a request is pending", async () => {
    const rows = [exampleApproval(), exampleApproval({ request_id: "1".repeat(32) })];
    server(rows);
    renderApp("/fleet");
    const link = await screen.findByRole("link", { name: "Approvals, requests waiting" });
    expect(link.querySelector(".nav__dot")).not.toBeNull();
    expect(link.textContent).not.toMatch(/\d/);
  });

  it("has no dot when nothing is pending", async () => {
    server([]);
    renderApp("/fleet");
    expect(await screen.findByRole("link", { name: "Approvals" })).toBeInTheDocument();
  });
});
