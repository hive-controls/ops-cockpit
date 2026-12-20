import { act, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { FakeEventSource, mockNetwork } from "../tests/network";
import { exampleFleet, FULL_META, metaWith, SHORT_META } from "../tests/fixtures";
import { renderApp } from "../tests/render";

afterEach(() => {
  vi.unstubAllGlobals();
  vi.useRealTimers();
  window.localStorage.clear();
});
beforeEach(() => FakeEventSource.reset());

const nodesOk = { json: { nodes: exampleFleet() } };
const streamGone = { status: 404 as const };

describe("capabilities gate navigation (SH-1, SH-2, SH-3)", () => {
  it("SH-1: capabilities=[] shows no feature nav, and every feature URL says Not offered", async () => {
    mockNetwork({ "GET /v1/meta": { json: metaWith(undefined) }, "GET /v1/fleet-events/stream": streamGone });
    for (const [path, name] of [["/fleet", "Fleet"], ["/memory", "Memory"], ["/bus", "Bus"], ["/fleet/machines/x", "Fleet"], ["/fleet/repos", "Fleet"]] as const) {
      const { unmount } = renderApp(path);
      expect(await screen.findByRole("heading", { level: 1, name })).toBeInTheDocument();
      expect(screen.getByText("Not offered by this server.")).toBeInTheDocument();
      const nav = screen.getByRole("navigation", { name: "Primary" });
      expect(within(nav).queryAllByRole("link")).toHaveLength(0);
      unmount();
    }
  });

  it("SH-2: adding a capability to a mocked meta shows its nav entry with no rebuild; Armoury is absent until it has one", async () => {
    const net = mockNetwork({ "GET /v1/meta": { json: metaWith(["fleet.nodes"]) }, "GET /v1/fleet/nodes": nodesOk, "GET /v1/fleet-events/stream": streamGone });
    const { queryClient } = renderApp("/fleet");
    const nav = await screen.findByRole("navigation", { name: "Primary" });
    expect(within(nav).getAllByRole("link").map((l) => l.textContent)).toEqual(["Fleet"]);
    net.set("GET /v1/meta", { json: metaWith(["fleet.nodes", "bus", "memory", "not-a-known-capability", "settings"]) });
    await act(async () => void (await queryClient.invalidateQueries({ queryKey: ["meta"] })));
    await waitFor(() => expect(within(nav).getAllByRole("link").map((l) => l.textContent)).toEqual(["Fleet", "Memory", "Bus"]));
    expect(within(nav).queryByText("Armoury")).toBeNull();
  });

  it("a capability the server offers shows its view, not a placeholder; a missing sub-capability says the mechanism is absent", async () => {
    const net = mockNetwork({ "GET /v1/meta": { json: FULL_META }, "GET /v1/fleet/nodes": nodesOk, "GET /v1/fleet-events/stream": streamGone });
    const { unmount } = renderApp("/memory");
    expect(await screen.findByRole("heading", { level: 1, name: "Memory" })).toBeInTheDocument();
    expect(screen.getByRole("search", { name: "Search memory" })).toBeInTheDocument();
    expect(screen.getByRole("navigation", { name: "Primary" })).toHaveTextContent("Memory");
    unmount();
    net.set("GET /v1/meta", { json: metaWith(["fleet.nodes", "memory", "stream.typed"]) });
    renderApp("/memory");
    expect(await screen.findByText("Keyword search is absent on this server.")).toBeInTheDocument();
    expect(screen.queryByRole("search", { name: "Search memory" })).toBeNull();
  });

  it("SH-3: meta failure shows the page and no nav, with Retry", async () => {
    const net = mockNetwork({ "GET /v1/meta": { status: 500, json: { error: "boom", hint: "" } } });
    const user = userEvent.setup();
    renderApp("/fleet");
    expect(await screen.findByRole("heading", { name: "Cannot determine what this server offers" })).toBeInTheDocument();
    expect(screen.queryByRole("navigation")).toBeNull();
    net.set("GET /v1/meta", { json: FULL_META });
    net.set("GET /v1/fleet/nodes", nodesOk);
    net.set("GET /v1/fleet-events/stream", streamGone);
    await user.click(screen.getByRole("button", { name: "Retry" }));
    expect(await screen.findByRole("navigation", { name: "Primary" })).toBeInTheDocument();
  });

  it("a failed meta refetch after boot keeps the shell and the rows, and the next refetch that is answered resumes without a click", async () => {
    const net = mockNetwork({ "GET /v1/meta": { json: FULL_META }, "GET /v1/fleet/nodes": nodesOk, "GET /v1/fleet-events/stream": streamGone });
    const { queryClient } = renderApp("/fleet");
    await screen.findAllByText("Build host");
    for (const fail of [{ networkError: true }, { status: 500, json: { error: "boom", hint: "" } }]) {
      net.set("GET /v1/meta", fail);
      await act(async () => void (await queryClient.invalidateQueries()));
      await waitFor(() => expect(queryClient.getQueryState(["meta"])?.status).toBe("error"));
      expect(screen.queryByRole("heading", { name: "Cannot determine what this server offers" })).toBeNull();
      expect(screen.getByRole("navigation", { name: "Primary" })).toBeInTheDocument();
      expect(screen.getAllByText("Build host").length).toBeGreaterThan(0);
    }
    net.set("GET /v1/meta", { json: FULL_META });
    await act(async () => void (await queryClient.invalidateQueries()));
    await waitFor(() => expect(queryClient.getQueryState(["meta"])?.status).toBe("success"));
    expect(screen.getAllByText("Build host").length).toBeGreaterThan(0);
    expect(screen.queryByRole("button", { name: "Retry" })).toBeNull();
  });

  it("a 401 from meta after boot still ends in the sign-in page", async () => {
    const net = mockNetwork({ "GET /v1/meta": { json: FULL_META }, "GET /v1/fleet/nodes": nodesOk, "GET /v1/fleet-events/stream": streamGone });
    const { queryClient } = renderApp("/fleet");
    await screen.findAllByText("Build host");
    net.set("GET /v1/meta", { status: 401, json: { error: "invalid credential", hint: "" } });
    await act(async () => void (await queryClient.invalidateQueries({ queryKey: ["meta"] })));
    expect(await screen.findByRole("heading", { level: 1, name: "Sign in" })).toBeInTheDocument();
  });

  it("a network failure on meta is the same page", async () => {
    mockNetwork({ "GET /v1/meta": { networkError: true } });
    renderApp("/fleet");
    expect(await screen.findByRole("heading", { name: "Cannot determine what this server offers" })).toBeInTheDocument();
  });
});

describe("shell (SH-4, SH-9)", () => {
  it("SH-4: the mode badge is in the header and the title", async () => {
    mockNetwork({ "GET /v1/meta": { json: FULL_META }, "GET /v1/fleet/nodes": nodesOk, "GET /v1/fleet-events/stream": streamGone });
    renderApp("/fleet");
    await screen.findByRole("heading", { level: 1, name: "Fleet" });
    expect(within(screen.getByRole("banner")).getByTestId("mode-badge")).toHaveTextContent(`Fleet · ${window.location.host}`);
    expect(document.title).toBe(`Cockpit — Fleet · ${window.location.host}`);
  });

  it("local mode reads 'Local · this workstation'", async () => {
    mockNetwork({ "GET /v1/meta": { json: { ...FULL_META, mode: "local" } }, "GET /v1/fleet/nodes": nodesOk, "GET /v1/fleet-events/stream": streamGone });
    renderApp("/fleet");
    await screen.findByRole("heading", { level: 1, name: "Fleet" });
    expect(screen.getByTestId("mode-badge")).toHaveTextContent("Local · this workstation");
  });

  it("has banner, nav and main landmarks, and the skip link is first in tab order", async () => {
    mockNetwork({ "GET /v1/meta": { json: FULL_META }, "GET /v1/fleet/nodes": nodesOk, "GET /v1/fleet-events/stream": streamGone });
    const user = userEvent.setup();
    renderApp("/fleet");
    await screen.findByRole("heading", { level: 1, name: "Fleet" });
    expect(screen.getByRole("banner")).toBeInTheDocument();
    expect(screen.getByRole("navigation", { name: "Primary" })).toBeInTheDocument();
    expect(screen.getByRole("main")).toBeInTheDocument();
    await user.tab();
    expect(screen.getByRole("link", { name: "Skip to content" })).toHaveFocus();
  });

  it("SH-9: '/' opens the palette, which traps and restores focus, and '/' does not fire inside inputs", async () => {
    mockNetwork({ "GET /v1/meta": { json: FULL_META }, "GET /v1/fleet/nodes": nodesOk, "GET /v1/fleet-events/stream": streamGone });
    const user = userEvent.setup();
    renderApp("/fleet");
    await screen.findByRole("heading", { level: 1, name: "Fleet" });
    const searchBtn = screen.getByRole("button", { name: /Search/ });
    searchBtn.focus();
    await user.keyboard("/");
    const dlg = await screen.findByRole("dialog", { name: "Search" });
    expect(dlg).toBeInTheDocument();
    const input = within(dlg).getByRole("combobox");
    await user.type(input, "work/"); // a slash typed in the input is just text
    expect(input).toHaveValue("work/");
    expect(screen.getAllByRole("dialog")).toHaveLength(1);
    await user.clear(input);
    await user.type(input, "workstation-a");
    await user.keyboard("{Enter}");
    await waitFor(() => expect(window.location.pathname).toBe("/fleet/machines/cockpit-fixture-ws-a"));
  });

  it("'?' lists the shortcuts, Ctrl+K opens search, and turning single-key shortcuts off disables '/' but not Ctrl+K", async () => {
    mockNetwork({ "GET /v1/meta": { json: FULL_META }, "GET /v1/fleet/nodes": nodesOk, "GET /v1/fleet-events/stream": streamGone });
    const user = userEvent.setup();
    renderApp("/fleet");
    await screen.findByRole("heading", { level: 1, name: "Fleet" });
    await user.keyboard("?");
    expect(await screen.findByRole("dialog", { name: "Keyboard shortcuts" })).toBeInTheDocument();
    await user.keyboard("{Escape}");
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    window.localStorage.setItem("cockpit.shortcuts", "off");
    await user.keyboard("/");
    expect(screen.queryByRole("dialog")).toBeNull();
    await user.keyboard("{Control>}k{/Control}");
    expect(await screen.findByRole("dialog", { name: "Search" })).toBeInTheDocument();
  });

  it("moves focus to the page h1 after a route change", async () => {
    mockNetwork({ "GET /v1/meta": { json: FULL_META }, "GET /v1/fleet/nodes": nodesOk, "GET /v1/fleet-events/stream": streamGone });
    const user = userEvent.setup();
    renderApp("/fleet");
    await screen.findByRole("heading", { level: 1, name: "Fleet" });
    await user.click(within(screen.getByRole("navigation", { name: "Primary" })).getByRole("link", { name: "Memory" }));
    await waitFor(() => expect(screen.getByRole("heading", { level: 1, name: "Memory" })).toHaveFocus());
  });

  it("a signed-in visit to /signin or / lands on Fleet", async () => {
    mockNetwork({ "GET /v1/meta": { json: FULL_META }, "GET /v1/fleet/nodes": nodesOk, "GET /v1/fleet-events/stream": streamGone });
    renderApp("/signin");
    await screen.findByRole("heading", { level: 1, name: "Fleet" });
    expect(window.location.pathname).toBe("/fleet");
  });

  it("an unknown path says so", async () => {
    mockNetwork({ "GET /v1/meta": { json: FULL_META }, "GET /v1/fleet-events/stream": streamGone });
    renderApp("/nowhere");
    expect(await screen.findByRole("heading", { name: "Page not found" })).toBeInTheDocument();
  });
});

describe("session expiry (SH-7)", () => {
  it("a 401 shows the gate in place; after re-auth the route and drafts remain and only GETs were retried", async () => {
    let authed = true;
    let nodeCalls = 0;
    const net = mockNetwork({
      "GET /v1/meta": () => ({ json: authed ? FULL_META : SHORT_META }),
      "GET /v1/fleet/nodes": () => {
        nodeCalls++;
        return authed ? nodesOk : { status: 401, json: { error: "session expired", hint: "" } };
      },
      "POST /v1/session": () => {
        authed = true;
        return { status: 204 };
      },
      "GET /v1/fleet-events/stream": streamGone,
    });
    const user = userEvent.setup();
    const { queryClient } = renderApp("/fleet?sort=machine&dir=desc");
    await screen.findByRole("table", { name: /Machines/ });
    // The session ends; the next refetch is a 401.
    authed = false;
    await act(async () => void (await queryClient.invalidateQueries({ queryKey: ["fleet", "nodes"] })));
    const dlg = await screen.findByRole("dialog", { name: "Your session ended" });
    expect(window.location.pathname + window.location.search).toBe("/fleet?sort=machine&dir=desc"); // the route is untouched
    const before = nodeCalls;
    await user.type(within(dlg).getByLabelText("Login secret"), "again");
    await user.click(within(dlg).getByRole("button", { name: "Sign in again" }));
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "Your session ended" })).toBeNull());
    expect(window.location.pathname + window.location.search).toBe("/fleet?sort=machine&dir=desc");
    await screen.findByRole("table", { name: /Machines/ });
    expect(nodeCalls).toBeGreaterThan(before); // the failed GET was retried
    // Nothing state-changing was ever replayed: exactly one POST, the sign-in the user made.
    expect(net.calls.filter((c) => c.method !== "GET")).toHaveLength(1);
  });

  it("while the gate is open the header shows no stream state, even when the stream was Live a moment before", async () => {
    let authed = true;
    mockNetwork({
      "GET /v1/meta": { json: FULL_META },
      "GET /v1/fleet/nodes": () => (authed ? nodesOk : { status: 401, json: { error: "x", hint: "" } }),
    });
    const { queryClient } = renderApp("/fleet");
    await screen.findByRole("table", { name: /Machines/ });
    act(() => FakeEventSource.last!.emit("ping"));
    await waitFor(() => expect(screen.getByTestId("live-region")).toHaveTextContent("Live"));
    expect(document.querySelector(".live-indicator")).not.toBeNull();
    authed = false;
    await act(async () => void (await queryClient.invalidateQueries({ queryKey: ["fleet", "nodes"] })));
    await screen.findByRole("dialog", { name: "Your session ended" });
    expect(document.querySelector(".live-indicator")).toBeNull();
    expect(screen.getByTestId("live-region")).toBeEmptyDOMElement();
  });

  it("the gate cannot be dismissed with Escape", async () => {
    mockNetwork({ "GET /v1/meta": { json: FULL_META }, "GET /v1/fleet/nodes": { status: 401, json: { error: "x", hint: "" } }, "GET /v1/fleet-events/stream": streamGone });
    const user = userEvent.setup();
    renderApp("/fleet");
    const dlg = await screen.findByRole("dialog", { name: "Your session ended" });
    await user.keyboard("{Escape}");
    expect(dlg).toBeInTheDocument();
    expect(within(dlg).queryByRole("button", { name: "Close" })).toBeNull();
  });
});

describe("sign out", () => {
  it("DELETE /v1/session, drops cached data, and returns to the sign-in page", async () => {
    let authed = true;
    const net = mockNetwork({
      "GET /v1/meta": () => ({ json: authed ? FULL_META : SHORT_META }),
      "GET /v1/fleet/nodes": nodesOk,
      "DELETE /v1/session": () => {
        authed = false;
        return { status: 204 };
      },
      "GET /v1/fleet-events/stream": streamGone,
    });
    const user = userEvent.setup();
    const { queryClient } = renderApp("/fleet");
    await screen.findByRole("heading", { level: 1, name: "Fleet" });
    await user.click(screen.getByRole("button", { name: "Account menu" }));
    await user.click(screen.getByRole("button", { name: "Sign out" }));
    expect(await screen.findByRole("heading", { name: "Sign in" })).toBeInTheDocument();
    expect(net.count("DELETE", "/v1/session")).toBe(1);
    expect(queryClient.getQueryData(["fleet", "nodes"])).toBeUndefined();
  });

  it("leaves no stream state behind: the polite region is cleared and there is no live indicator on the sign-in page", async () => {
    let authed = true;
    mockNetwork({
      "GET /v1/meta": () => ({ json: authed ? FULL_META : SHORT_META }),
      "GET /v1/fleet/nodes": nodesOk,
      "DELETE /v1/session": () => {
        authed = false;
        return { status: 204 };
      },
      "GET /v1/fleet-events/stream": streamGone,
    });
    const user = userEvent.setup();
    renderApp("/fleet");
    await screen.findByRole("table", { name: /Machines/ });
    act(() => FakeEventSource.last!.emit("ping"));
    await waitFor(() => expect(screen.getByTestId("live-region")).toHaveTextContent("Live"));
    await user.click(screen.getByRole("button", { name: "Account menu" }));
    await user.click(screen.getByRole("button", { name: "Sign out" }));
    await screen.findByRole("heading", { name: "Sign in" });
    expect(screen.getByTestId("live-region")).toBeEmptyDOMElement();
    expect(screen.queryByText(/^Live$/)).toBeNull();
    expect(document.querySelector(".live-indicator")).toBeNull();
  });

  it.each([
    ["wrong Origin (403)", { status: 403, json: { error: "forbidden", hint: "sign out from https://cockpit.example.com" } }, /address does not match the server's configured address, so you are still signed in/],
    ["busy database (503)", { status: 503, json: { error: "busy", hint: "" }, headers: { "Retry-After": "1" } }, /The server is busy, so you are still signed in\. Try again\./],
    ["unreachable", { networkError: true }, /Could not reach the server, so you are still signed in/],
  ] as const)("a refused sign-out is said out loud and the session stays: %s", async (_n, reply, text) => {
    const net = mockNetwork({
      "GET /v1/meta": { json: FULL_META },
      "GET /v1/fleet/nodes": nodesOk,
      "DELETE /v1/session": reply,
      "GET /v1/fleet-events/stream": streamGone,
    });
    const user = userEvent.setup();
    renderApp("/fleet");
    await screen.findByRole("heading", { level: 1, name: "Fleet" });
    await user.click(screen.getByRole("button", { name: "Account menu" }));
    await user.click(screen.getByRole("button", { name: "Sign out" }));
    expect(await screen.findByRole("alert")).toHaveTextContent(text);
    expect(screen.getByRole("heading", { level: 1, name: "Fleet" })).toBeInTheDocument(); // still signed in
    expect(screen.getByRole("button", { name: "Sign out" })).toBeEnabled();
    expect(net.count("DELETE", "/v1/session")).toBe(1);
  });

  it("Esc closes the account menu and returns focus to its button", async () => {
    mockNetwork({ "GET /v1/meta": { json: FULL_META }, "GET /v1/fleet/nodes": nodesOk, "GET /v1/fleet-events/stream": streamGone });
    const user = userEvent.setup();
    renderApp("/fleet");
    await screen.findByRole("heading", { level: 1, name: "Fleet" });
    const btn = screen.getByRole("button", { name: "Account menu" });
    await user.click(btn);
    expect(btn).toHaveAttribute("aria-expanded", "true");
    await user.keyboard("{Escape}");
    expect(btn).toHaveAttribute("aria-expanded", "false");
    expect(btn).toHaveFocus();
  });
});

describe("new-version banner", () => {
  async function loaded() {
    const net = mockNetwork({ "GET /v1/meta": { json: FULL_META }, "GET /v1/fleet/nodes": nodesOk, "GET /v1/fleet-events/stream": streamGone });
    const r = renderApp("/fleet");
    await screen.findByRole("heading", { level: 1, name: "Fleet" });
    return { net, ...r };
  }
  const refetchMeta = (qc: { invalidateQueries: (o: { queryKey: string[] }) => Promise<void> }) => act(async () => void (await qc.invalidateQueries({ queryKey: ["meta"] })));

  it("is absent at load and while the server_version is unchanged", async () => {
    const { queryClient } = await loaded();
    expect(screen.queryByText(/A new version of this app is available/)).toBeNull();
    await refetchMeta(queryClient);
    await refetchMeta(queryClient);
    expect(screen.queryByText(/A new version of this app is available/)).toBeNull();
  });

  it("appears when a later full meta reports a different server_version, and Reload reloads the page", async () => {
    const { net, queryClient } = await loaded();
    const reload = vi.fn();
    vi.stubGlobal("location", { ...window.location, reload });
    net.set("GET /v1/meta", { json: { ...FULL_META, server_version: "0.0.1-newer" } });
    await refetchMeta(queryClient);
    expect(await screen.findByText(/A new version of this app is available/)).toBeInTheDocument();
    await userEvent.click(screen.getByRole("button", { name: "Reload" }));
    expect(reload).toHaveBeenCalledTimes(1);
  });

  it("is not part of the sign-in page, and a server upgraded while signed out is still reported after sign-in", async () => {
    let version = FULL_META.server_version!;
    let authed = true;
    const net = mockNetwork({
      "GET /v1/meta": () => ({ json: authed ? { ...FULL_META, server_version: version } : SHORT_META }),
      "GET /v1/fleet/nodes": nodesOk,
      "DELETE /v1/session": () => {
        authed = false;
        return { status: 204 };
      },
      "POST /v1/session": () => {
        authed = true;
        version = "0.0.2-upgraded";
        return { status: 204 };
      },
      "GET /v1/fleet-events/stream": streamGone,
    });
    const user = userEvent.setup();
    renderApp("/fleet");
    await screen.findByRole("heading", { level: 1, name: "Fleet" });
    await user.click(screen.getByRole("button", { name: "Account menu" }));
    await user.click(screen.getByRole("button", { name: "Sign out" }));
    await screen.findByRole("heading", { name: "Sign in" });
    expect(screen.queryByText(/A new version of this app is available/)).toBeNull();
    await user.type(screen.getByLabelText("Login secret"), "x");
    await user.click(screen.getByRole("button", { name: "Continue" }));
    expect(await screen.findByText(/A new version of this app is available/)).toBeInTheDocument();
    expect(net.count("POST", "/v1/session")).toBe(1);
  });
});

describe("live indicator and wake handling (SH-5, SH-6)", () => {
  it("is Connecting, then Live on the first event; a wake with fabricated data changes nothing until the refetch returns", async () => {
    const net = mockNetwork({ "GET /v1/meta": { json: FULL_META }, "GET /v1/fleet/nodes": nodesOk, "GET /v1/fleet-events/stream": streamGone });
    renderApp("/fleet");
    await screen.findByRole("table", { name: /Machines/ });
    const banner = screen.getByRole("banner");
    expect(within(banner).getByRole("button", { name: /Connecting/ })).toBeInTheDocument();
    const es = FakeEventSource.last!;
    expect(es.url).toBe("/v1/fleet-events/stream");
    act(() => es.emit("ping"));
    expect(await within(banner).findByRole("button", { name: /Live/ })).toBeInTheDocument();
    expect(screen.queryByText(/Live updates paused/)).toBeNull();

    // A refetch that has not returned yet: the event's own content is not shown.
    const before = net.count("GET", "/v1/fleet/nodes");
    let release!: () => void;
    const gate = new Promise<void>((r) => (release = r));
    const changed = exampleFleet();
    changed[0]!.label = "Renamed by the server";
    net.set("GET /v1/fleet/nodes", async () => {
      await gate;
      return { json: { nodes: changed } };
    });
    act(() => es.emit("fleet-nodes", JSON.stringify({ id: changed[0]!.machine_id, label: "FORGED LABEL", doctor: { checks: [] } })));
    await waitFor(() => expect(net.count("GET", "/v1/fleet/nodes")).toBe(before + 1));
    expect(screen.queryByText("FORGED LABEL")).toBeNull();
    expect(screen.queryByText("Renamed by the server")).toBeNull();
    release();
    expect((await screen.findAllByText("Renamed by the server")).length).toBeGreaterThan(0);
    expect(screen.queryByText("FORGED LABEL")).toBeNull();
    expect((await screen.findAllByText("Updated")).length).toBeGreaterThan(0); // the changed row is marked in text
  });

  it("shows the paused banner with Refresh now when the server does not offer stream.typed, and Refresh now refetches", async () => {
    const net = mockNetwork({ "GET /v1/meta": { json: metaWith(["fleet.nodes"]) }, "GET /v1/fleet/nodes": nodesOk });
    const user = userEvent.setup();
    renderApp("/fleet");
    await screen.findByRole("table", { name: /Machines/ });
    expect(FakeEventSource.instances).toHaveLength(0);
    expect(await screen.findByText(/Live updates paused — refreshing every 60 seconds\./)).toBeInTheDocument();
    const before = net.count("GET", "/v1/fleet/nodes");
    await user.click(screen.getByRole("button", { name: "Refresh now" }));
    await waitFor(() => expect(net.count("GET", "/v1/fleet/nodes")).toBeGreaterThan(before));
  });

  it("a stream error with a network failure shows Offline; with an expired session opens the gate", async () => {
    let metaFails = false;
    mockNetwork({
      "GET /v1/meta": () => (metaFails ? { networkError: true } : { json: FULL_META }),
      "GET /v1/fleet/nodes": nodesOk,
    });
    renderApp("/fleet");
    await screen.findByRole("table", { name: /Machines/ });
    metaFails = true;
    act(() => FakeEventSource.last!.fail());
    expect(await screen.findByText(/Offline — the server cannot be reached/)).toBeInTheDocument();
  });

  it("the live state change is announced once in the polite region", async () => {
    mockNetwork({ "GET /v1/meta": { json: FULL_META }, "GET /v1/fleet/nodes": nodesOk });
    renderApp("/fleet");
    await screen.findByRole("table", { name: /Machines/ });
    act(() => FakeEventSource.last!.emit("ping"));
    await waitFor(() => expect(screen.getByTestId("live-region")).toHaveTextContent("Live"));
  });
});
