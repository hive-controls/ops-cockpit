import { screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { FakeEventSource, mockNetwork, type Reply } from "../../tests/network";
import { exampleFleet, FULL_META, SHORT_META } from "../../tests/fixtures";
import { renderApp } from "../../tests/render";
import type { SessionRequest } from "../generated/cockpitapi";
import { NOT_CONFIGURED, SESSION_NOT_KEPT } from "./SignIn";

const CANARY = "canary-7f3a9c-do-not-leak";
afterEach(() => {
  vi.unstubAllGlobals();
  window.localStorage.clear();
  window.sessionStorage.clear();
});
beforeEach(() => FakeEventSource.reset());

function signedOutNet(session: Reply | ((b: string | undefined) => Reply), metaAfter: unknown = FULL_META) {
  let signedIn = false;
  return mockNetwork({
    "GET /v1/meta": () => ({ json: signedIn ? metaAfter : SHORT_META }),
    "POST /v1/session": (c) => {
      const r = typeof session === "function" ? session(c.body) : session;
      if ((r.status ?? 200) < 300) signedIn = true;
      return r;
    },
    "GET /v1/fleet/nodes": () => ({ json: { nodes: exampleFleet() } }),
    "GET /v1/fleet-events/stream": { status: 404 },
  });
}

describe("sign-in page (SH-8, SH-10)", () => {
  it("shows the mode badge from the short meta and no capability list or nav", async () => {
    signedOutNet({ status: 204 });
    renderApp("/fleet");
    expect(await screen.findByRole("heading", { name: "Sign in" })).toBeInTheDocument();
    expect(screen.getByTestId("mode-badge")).toHaveTextContent(`Fleet · ${window.location.host}`);
    expect(screen.queryByRole("navigation")).toBeNull();
    expect(document.title).toContain("Fleet");
  });

  it("the form is method=post and the secret field is a password field", async () => {
    signedOutNet({ status: 204 });
    renderApp("/signin");
    const field = await screen.findByLabelText("Login secret");
    expect(field).toHaveAttribute("type", "password");
    expect(field).toHaveAttribute("autocomplete", "current-password");
    expect(field.closest("form")).toHaveAttribute("method", "post");
    expect(field.closest("form")).not.toHaveAttribute("action"); // never a GET with the secret in the URL
  });

  it("signs in: the secret is sent once, in a JSON body to POST /v1/session only, and the field is cleared", async () => {
    const net = signedOutNet({ status: 204 });
    const user = userEvent.setup();
    renderApp("/fleet");
    const field = await screen.findByLabelText("Login secret");
    await user.type(field, CANARY);
    await user.click(screen.getByRole("button", { name: "Continue" }));
    // Signed in: the app shows the Fleet Board at the same route.
    expect(await screen.findByRole("heading", { name: "Fleet" })).toBeInTheDocument();
    const posts = net.calls.filter((c) => c.method === "POST");
    expect(posts).toHaveLength(1);
    expect(posts[0]!.url).toBe("/v1/session");
    expect(JSON.parse(posts[0]!.body!)).toEqual({ login_secret: CANARY });
    expect(window.location.pathname).toBe("/fleet");
  });

  it("X-7 canary: the secret reaches no URL, storage, history, DOM, console or other request", async () => {
    const logs: string[] = [];
    for (const m of ["log", "info", "warn", "error", "debug"] as const) vi.spyOn(console, m).mockImplementation((...a) => void logs.push(a.map(String).join(" ")));
    const net = signedOutNet({ status: 401, json: { error: "invalid login secret", hint: "" } });
    const user = userEvent.setup();
    const { queryClient } = renderApp("/fleet");
    const field = await screen.findByLabelText("Login secret");
    await user.type(field, CANARY);
    await user.click(screen.getByRole("button", { name: "Continue" }));
    await screen.findByRole("alert");
    expect(field).toHaveValue(""); // cleared immediately, even on failure
    // Where it must not be:
    expect(window.location.href).not.toContain(CANARY);
    expect(JSON.stringify(window.history.state ?? null)).not.toContain(CANARY);
    expect(JSON.stringify({ ...window.localStorage })).not.toContain(CANARY);
    expect(JSON.stringify({ ...window.sessionStorage })).not.toContain(CANARY);
    expect(document.cookie).not.toContain(CANARY);
    expect(document.body.innerHTML).not.toContain(CANARY);
    expect(JSON.stringify(queryClient.getQueryCache().getAll().map((q) => [q.queryKey, q.state.data, q.state.error]))).not.toContain(CANARY);
    expect(logs.join("\n")).not.toContain(CANARY);
    // The only request that carried it is the sign-in POST:
    for (const c of net.calls) {
      const carries = c.url.includes(CANARY) || (c.body ?? "").includes(CANARY) || JSON.stringify(c.headers).includes(CANARY);
      expect(carries, `${c.method} ${c.url}`).toBe(c.method === "POST" && c.url === "/v1/session");
    }
  });

  describe("every failure is tied to the field and focused", () => {
    const cases: [string, Reply, RegExp][] = [
      ["wrong secret (generic)", { status: 401, json: { error: "invalid login secret", hint: "" } }, /The login secret was not accepted\./],
      ["origin mismatch (403)", { status: 403, json: { error: "origin mismatch", hint: "" } }, /does not match the server's configured address/],
      ["malformed (400)", { status: 400, json: { error: "bad request", hint: "" } }, /could not read the sign-in request/],
      ["no login secret configured (501): says so and names the operator's step", { status: 501, json: { error: "sign-in is not configured on this server", hint: "x" } }, /Sign-in is not set up on this server\. The operator sets OPS_COCKPIT_LOGIN_SECRET/],
      ["database busy (503), no Retry-After", { status: 503, json: { error: "the server's database is busy", hint: "try again in a moment" } }, /The server is busy\. Nothing was lost; try again\./],
      ["network", { networkError: true }, /Could not reach the server/],
      ["server error", { status: 500, json: { error: "x", hint: "" } }, /Sign-in failed \(POST \/v1\/session → 500\)/],
    ];
    it.each(cases)("%s", async (_n, reply, text) => {
      signedOutNet(reply);
      const user = userEvent.setup();
      renderApp("/fleet");
      const field = await screen.findByLabelText("Login secret");
      await user.type(field, "wrong");
      await user.click(screen.getByRole("button", { name: "Continue" }));
      const err = await screen.findByRole("alert");
      expect(err).toHaveTextContent(text);
      await waitFor(() => expect(field).toHaveFocus());
      expect(field).toHaveAttribute("aria-invalid", "true");
      expect(field.getAttribute("aria-describedby")).toBe(err.id);
      expect(err.textContent).not.toContain("wrong"); // never echoes what was typed
    });
  });

  it("429 honours Retry-After with a countdown and blocks submission meanwhile", async () => {
    signedOutNet({ status: 429, json: { error: "too many", hint: "" }, headers: { "Retry-After": "7" } });
    const user = userEvent.setup();
    renderApp("/fleet");
    const field = await screen.findByLabelText("Login secret");
    await user.type(field, "x");
    await user.click(screen.getByRole("button", { name: "Continue" }));
    const err = await screen.findByRole("alert");
    expect(err).toHaveTextContent("Too many sign-in attempts. Try again in 7 s.");
    expect(screen.getByRole("button", { name: "Continue" })).toBeDisabled();
  });

  it("501 is plain and permanent: no countdown, the form stays usable once the operator has fixed it", async () => {
    signedOutNet({ status: 501, json: { error: "sign-in is not configured on this server", hint: "" } });
    const user = userEvent.setup();
    renderApp("/fleet");
    const field = await screen.findByLabelText("Login secret");
    await user.type(field, "x");
    await user.click(screen.getByRole("button", { name: "Continue" }));
    const err = await screen.findByRole("alert");
    expect(err).toHaveTextContent(NOT_CONFIGURED);
    expect(err.textContent).not.toMatch(/Try again in/);
    expect(screen.getByRole("button", { name: "Continue" })).toBeEnabled();
  });

  it("503 with Retry-After says try again, with the wait from the header, and is not reported as a wrong secret", async () => {
    signedOutNet({ status: 503, json: { error: "the server's database is busy", hint: "try again in a moment" }, headers: { "Retry-After": "2" } });
    const user = userEvent.setup();
    renderApp("/fleet");
    const field = await screen.findByLabelText("Login secret");
    await user.type(field, "x");
    await user.click(screen.getByRole("button", { name: "Continue" }));
    const err = await screen.findByRole("alert");
    expect(err).toHaveTextContent("The server is busy. Nothing was lost; try again. Try again in 2 s.");
    expect(err.textContent).not.toMatch(/not accepted|Sign-in failed/);
    expect(screen.getByRole("button", { name: "Continue" })).toBeDisabled();
    await waitFor(() => expect(screen.getByRole("button", { name: "Continue" })).toBeEnabled(), { timeout: 4000 });
  });

  it("the request body is exactly the contract's SessionRequest", async () => {
    const net = signedOutNet({ status: 204 });
    const user = userEvent.setup();
    renderApp("/fleet");
    await user.type(await screen.findByLabelText("Login secret"), "s3cret-for-body-test");
    await user.click(screen.getByRole("button", { name: "Continue" }));
    await screen.findByRole("heading", { level: 1, name: "Fleet" });
    const post = net.calls.find((c) => c.method === "POST")!;
    const sent: SessionRequest = JSON.parse(post.body!);
    expect(Object.keys(sent)).toEqual(["login_secret"]);
  });

  it("session not kept: the POST succeeded but meta is still the short form", async () => {
    mockNetwork({ "GET /v1/meta": { json: SHORT_META }, "POST /v1/session": { status: 204 } });
    const user = userEvent.setup();
    renderApp("/fleet");
    const field = await screen.findByLabelText("Login secret");
    await user.type(field, "x");
    await user.click(screen.getByRole("button", { name: "Continue" }));
    expect(await screen.findByRole("alert")).toHaveTextContent(SESSION_NOT_KEPT);
    await waitFor(() => expect(field).toHaveFocus());
  });

  it("an empty submit is refused without a request", async () => {
    const net = signedOutNet({ status: 204 });
    const user = userEvent.setup();
    renderApp("/fleet");
    await screen.findByLabelText("Login secret");
    await user.click(screen.getByRole("button", { name: "Continue" }));
    expect(await screen.findByRole("alert")).toHaveTextContent("Enter the login secret.");
    expect(net.calls.filter((c) => c.method === "POST")).toHaveLength(0);
  });
});
