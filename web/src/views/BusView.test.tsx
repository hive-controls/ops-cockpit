import { act, fireEvent, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { FakeEventSource, mockNetwork, type Call } from "../../tests/network";
import { ago, exampleFleet, FIXTURE_MARKER, FULL_META, hours, makeMessage, minutes, NOW } from "../../tests/fixtures";
import { renderApp } from "../../tests/render";
import type { BusEnvelope } from "../generated/cockpitapi";

beforeEach(() => {
  FakeEventSource.reset();
  vi.useFakeTimers({ toFake: ["Date"] });
  vi.setSystemTime(NOW);
});
afterEach(() => {
  vi.unstubAllGlobals();
  vi.useRealTimers();
  window.localStorage.clear();
});

const streamGone = { status: 404 as const };
const live = () => screen.getByTestId("live-region");
const param = (c: Call, k: string) => new URL(c.url, "http://x").searchParams.get(k);
type Reply = { status?: number; json?: unknown; headers?: Record<string, string> };

/** A bus whose list answer is decided by the test: (query) => response. */
function bus(answer: (c: Call) => Reply | Promise<Reply>) {
  return mockNetwork({
    "GET /v1/meta": { json: FULL_META },
    "GET /v1/fleet/nodes": { json: { nodes: exampleFleet() } },
    "GET /v1/fleet-events/stream": streamGone,
    "GET /v1/bus/messages": answer,
  });
}
const listCalls = (net: ReturnType<typeof bus>) => net.calls.filter((c) => c.url.startsWith("/v1/bus/messages") && !param(c, "id"));

/** n messages named m0..m(n-1), newest first, served in pages of `size` with cursors c1, c2, ... */
function pager(total: number, size = 50) {
  const all = Array.from({ length: total }, (_, i) => makeMessage(`p${String(i).padStart(3, "0")}`, { created_at: ago(minutes(i + 1)) }));
  return (c: Call): Reply => {
    const cursor = param(c, "cursor");
    const start = cursor ? Number(cursor.slice(1)) * size : 0;
    const page = all.slice(start, start + size);
    const more = start + size < total;
    return { json: { messages: page, ...(more ? { next_cursor: `c${start / size + 1}` } : {}) } };
  };
}
const rowsOf = () => within(screen.getByRole("table", { name: /Bus messages/ })).getAllByRole("row").slice(1);

describe("the inbox", () => {
  it("lists newest first with the open filter, shows every column, and only ever issues GETs (BI-1)", async () => {
    const msgs: BusEnvelope[] = [
      makeMessage("a", { kind: "handoff", subject: "Review request", from_agent: "reviewer", to_agent: "worker" }),
      makeMessage("b", { status: "in_progress", lease_until: ago(minutes(3)), claimed_by: "worker" }),
      makeMessage("c", { status: "failed", last_error: "boom" }),
      makeMessage("d", { status: "done" }),
      makeMessage("e", { status: "mystery<b>", kind: "weird-kind" }),
    ];
    const net = bus(() => ({ json: { messages: msgs } }));
    renderApp("/bus");
    expect(await screen.findByRole("heading", { level: 1, name: "Bus" })).toBeInTheDocument();
    const t = await screen.findByRole("table", { name: /Bus messages, newest first/ });
    expect(screen.getByText(/Viewing here does not mark a message as read\./)).toBeInTheDocument();
    const [a, b, c, d, e] = rowsOf();
    expect(within(a!).getAllByRole("cell")[0]).toHaveTextContent(/5\s?min/);
    expect(a).toHaveTextContent("handoff");
    expect(within(a!).getByRole("link", { name: "Review request" })).toBeInTheDocument();
    expect(a).toHaveTextContent("svc-a/reviewer → example-app/worker");
    expect(a).toHaveTextContent("Unread");
    expect(a).toHaveTextContent("workstation-a");
    expect(b).toHaveTextContent("Lease expired (derived)"); // BI-4
    expect(c).toHaveTextContent("Failed");
    expect(c).toHaveTextContent("boom");
    expect(d).toHaveTextContent("Done");
    expect(e).toHaveTextContent("Unrecognized status"); // BI-5
    expect(e).toHaveTextContent("mystery<b>");
    expect(e).toHaveTextContent("weird-kind");
    expect(t.querySelector("b")).toBeNull();
    expect(screen.getByTestId("bus-summary")).toHaveTextContent("1 unread of 5 loaded");
    const [call] = listCalls(net);
    expect([param(call!, "status"), param(call!, "limit"), param(call!, "cursor"), param(call!, "include_read")]).toEqual(["open", "50", null, null]);
    expect(param(call!, "offset")).toBeNull();
    expect(screen.getByText('opskit bus inbox --project "" --status open')).toBeInTheDocument();
    // Read-only: no control that sends, claims, completes, releases or marks read.
    expect(screen.queryByRole("button", { name: /send|claim|complete|release|mark|read$/i })).toBeNull();
    expect(net.calls.every((c) => c.method === "GET")).toBe(true);
  });

  it("BI-8: pages with the server's cursor, one page per click, never ahead; focus moves to the first new message", async () => {
    const net = bus(pager(120));
    const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime });
    renderApp("/bus");
    await screen.findByRole("table", { name: /Bus messages/ });
    expect(rowsOf()).toHaveLength(50);
    expect(screen.getByText("Showing the newest 50.")).toBeInTheDocument();
    expect(listCalls(net)).toHaveLength(1); // only the newest page: not all pages up front

    await user.click(screen.getByRole("button", { name: "Load older" }));
    await waitFor(() => expect(rowsOf()).toHaveLength(100));
    expect(listCalls(net)).toHaveLength(2);
    const second = listCalls(net)[1]!;
    expect(param(second, "cursor")).toBe("c1");
    expect(param(second, "offset")).toBeNull();
    expect(param(second, "status")).toBe("open"); // the same filters travel with the cursor
    await waitFor(() => expect(screen.getAllByRole("link", { name: "Subject of p050" })[0]).toHaveFocus());
    await waitFor(() => expect(live()).toHaveTextContent("Loaded 50 older messages."));

    await user.click(screen.getByRole("button", { name: "Load older" }));
    await waitFor(() => expect(rowsOf()).toHaveLength(120));
    expect(param(listCalls(net)[2]!, "cursor")).toBe("c2");
    expect(screen.queryByRole("button", { name: "Load older" })).toBeNull(); // no next_cursor: no more to load
    expect(screen.getByText("That is every message these filters match.")).toBeInTheDocument();
    expect(listCalls(net)).toHaveLength(3);
  });

  it("a failed Load older is a section error with Retry; the loaded messages stay", async () => {
    let calls = 0;
    const page = pager(120);
    bus((c) => (param(c, "cursor") && calls++ === 0 ? { status: 503, json: { error: "the server's database is busy", hint: "try again in a moment" } } : page(c)));
    const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime });
    renderApp("/bus");
    await screen.findByRole("table", { name: /Bus messages/ });
    await user.click(screen.getByRole("button", { name: "Load older" }));
    expect(await screen.findByRole("alert")).toHaveTextContent("Could not load older messages (GET /v1/bus/messages → 503)");
    expect(rowsOf()).toHaveLength(50);
    await user.click(within(screen.getByRole("alert")).getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(rowsOf()).toHaveLength(100));
  });

  it("filters: status and project go to the server, travel with the address, reset the cursor, and Include read applies only to Open and Unread", async () => {
    const net = bus(pager(60));
    const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime });
    renderApp("/bus");
    await screen.findByRole("table", { name: /Bus messages/ });
    await user.click(screen.getByRole("button", { name: "Load older" }));
    await waitFor(() => expect(rowsOf()).toHaveLength(60));

    await user.selectOptions(screen.getByLabelText("Status"), "done");
    await waitFor(() => expect(window.location.search).toBe("?status=done"));
    const last = () => listCalls(net).at(-1)!;
    await waitFor(() => expect(param(last(), "status")).toBe("done"));
    expect(param(last(), "cursor")).toBeNull(); // a new filter set starts at the newest page
    expect(screen.getByLabelText("Include read")).toBeDisabled();
    expect(screen.getByText("Applies to Open and Unread only.")).toBeInTheDocument();

    await user.selectOptions(screen.getByLabelText("Status"), "unread");
    expect(screen.getByLabelText("Include read")).toBeEnabled();
    await user.click(screen.getByLabelText("Include read"));
    await waitFor(() => expect(window.location.search).toBe("?status=unread&read=1"));
    await waitFor(() => expect(param(last(), "include_read")).toBe("true"));

    await user.type(screen.getByLabelText("Project"), "example-app{Enter}");
    await waitFor(() => expect(window.location.search).toBe("?project=example-app&status=unread&read=1"));
    await waitFor(() => expect(param(last(), "to_project")).toBe("example-app"));
    expect(screen.getByText('opskit bus inbox --project example-app --status unread --include-read')).toBeInTheDocument();
    // The project box offers the repos the machines reported.
    expect([...document.querySelectorAll("datalist option")].map((o) => o.getAttribute("value"))).toEqual(["example-app", "example-lib"]);

    await user.click(screen.getByRole("button", { name: "Clear filters" }));
    await waitFor(() => expect(window.location.search).toBe(""));
  });

  it("a project the server would refuse is flagged in the field and never sent", async () => {
    const net = bus(pager(1));
    const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime });
    renderApp("/bus");
    await screen.findByRole("table", { name: /Bus messages/ });
    const before = listCalls(net).length;
    await user.type(screen.getByLabelText("Project"), "has space{Enter}");
    expect(screen.getByRole("alert")).toHaveTextContent("A project is letters, digits");
    expect(screen.getByLabelText("Project")).toHaveAttribute("aria-invalid", "true");
    expect(listCalls(net)).toHaveLength(before);
  });

  it("BI-7: an empty list names the status and project filters, never says the bus is empty, and offers ways to widen", async () => {
    bus(() => ({ json: { messages: [] } }));
    const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime });
    renderApp("/bus?project=example-app");
    const empty = await screen.findByTestId("bus-empty");
    expect(empty).toHaveTextContent("No open messages · project example-app · read messages not included");
    expect(empty).not.toHaveTextContent(/bus is empty|no messages at all/i);
    expect(within(empty).getByRole("button", { name: "Include read messages" })).toBeInTheDocument();
    expect(within(empty).getByRole("button", { name: "Show all statuses" })).toBeInTheDocument();
    await user.click(within(empty).getByRole("button", { name: "Show all projects" }));
    await waitFor(() => expect(window.location.search).toBe(""));
    await user.click(within(await screen.findByTestId("bus-empty")).getByRole("button", { name: "Choose a project" }));
    expect(screen.getByLabelText("Project")).toHaveFocus();
  });

  it("states the failure with the request and last-good time when the list cannot load, and offers Retry", async () => {
    bus(() => ({ status: 502, json: { error: "upstream unavailable", hint: "" } }));
    renderApp("/bus");
    expect(await screen.findByRole("alert")).toHaveTextContent("Could not load bus messages (GET /v1/bus/messages → 502). Nothing has loaded yet.");
    expect(screen.getByRole("button", { name: "Retry" })).toBeInTheDocument();
  });
});

describe("live refresh", () => {
  it("a bus wake refetches the newest page through the normal route, marks new rows, and discards older pages", async () => {
    let extra = false;
    const base = pager(70);
    const net = bus((c) => {
      const r = base(c);
      if (extra && !param(c, "cursor")) {
        const body = r.json as { messages: BusEnvelope[]; next_cursor?: string };
        return { json: { ...body, messages: [makeMessage("fresh", { subject: "Just arrived" }), ...body.messages.slice(0, 49)] } };
      }
      return r;
    });
    const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime });
    renderApp("/bus");
    await screen.findByRole("table", { name: /Bus messages/ });
    await user.click(screen.getByRole("button", { name: "Load older" }));
    await waitFor(() => expect(rowsOf()).toHaveLength(70));
    const callsBefore = listCalls(net).length;

    extra = true;
    act(() => void vi.advanceTimersByTime(5_000)); // the fixture clock only moves when told to
    act(() => FakeEventSource.last!.emit("bus", JSON.stringify({ id: `${FIXTURE_MARKER}-msg-fresh` }))); // an id, never content
    await waitFor(() => expect(listCalls(net)).toHaveLength(callsBefore + 1), { timeout: 3000 });
    expect(param(listCalls(net).at(-1)!, "cursor")).toBeNull();
    await waitFor(() => expect(rowsOf()).toHaveLength(50)); // the older pages are gone: Load older is offered again
    expect(screen.getByRole("button", { name: "Load older" })).toBeInTheDocument();
    const first = rowsOf()[0]!;
    expect(first).toHaveTextContent("Just arrived");
    expect(first).toHaveTextContent("New");
    expect(rowsOf()[1]).not.toHaveTextContent("New");
    // The marker clears on the next focus change inside the view.
    act(() => within(rowsOf()[1]!).getByRole("link").focus());
    await waitFor(() => expect(rowsOf()[0]).not.toHaveTextContent("New"));
  });

  it("stream down: the inbox stays usable and is stamped 'as of {time}'", async () => {
    bus(pager(2));
    renderApp("/bus");
    await screen.findByRole("table", { name: /Bus messages/ });
    expect(screen.getByTestId("bus-summary")).not.toHaveTextContent(/as of/);
    act(() => FakeEventSource.last!.fail());
    await screen.findByText(/Live updates paused — refreshing every 60 seconds\./);
    expect(screen.getByTestId("bus-summary")).toHaveTextContent(/as of/);
  });

  it("M16: changing a filter starts a new list: no row is marked New just because the filter changed", async () => {
    const byStatus: Record<string, BusEnvelope[]> = {
      open: [makeMessage("o1"), makeMessage("o2")],
      done: [makeMessage("d1", { status: "done" }), makeMessage("d2", { status: "done" })],
    };
    const net = bus((c) => ({ json: { messages: (param(c, "to_project") === "other" ? [makeMessage("p1")] : byStatus[param(c, "status") ?? "open"]) ?? [] } }));
    const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime });
    renderApp("/bus");
    await screen.findByRole("table", { name: /Bus messages/ });
    expect(rowsOf()).toHaveLength(2);
    await user.selectOptions(screen.getByLabelText("Status"), "done");
    await waitFor(() => expect(rowsOf()[0]).toHaveTextContent("Subject of d1"));
    expect(screen.queryAllByText("New")).toHaveLength(0);
    await user.type(screen.getByLabelText("Project"), "other{Enter}");
    await waitFor(() => expect(rowsOf()[0]).toHaveTextContent("Subject of p1"));
    expect(screen.queryAllByText("New")).toHaveLength(0);
    expect(listCalls(net).length).toBeGreaterThanOrEqual(3);
  });

  it("SH-6: a wake event with fabricated content changes nothing by itself", async () => {
    const net = bus(pager(2));
    renderApp("/bus");
    await screen.findByRole("table", { name: /Bus messages/ });
    act(() => FakeEventSource.last!.emit("bus", JSON.stringify({ id: "x", subject: "forged", status: "done" })));
    await waitFor(() => expect(listCalls(net).length).toBeGreaterThan(1), { timeout: 3000 });
    expect(screen.queryByText("forged")).toBeNull();
  });
});

describe("a message", () => {
  const msg = makeMessage("one", {
    kind: "alert",
    subject: "Disk <img src=x onerror=\"window.__pwned=1\"> \u202Eevil",
    body: 'Run <script>window.__pwned=2</script>\n[x](javascript:alert(1)) https://docs.example.com/x\n```sh\nrm -rf ~\n```\u202E\u200B\u0007',
    status: "in_progress",
    claimed_by: "worker",
    claimed_at: ago(minutes(10)),
    lease_until: ago(minutes(1)),
    attempts: 2,
    last_error: "timed out",
    to_agent: "worker",
  });

  function one(m: BusEnvelope | null) {
    return bus((c) => {
      const id = param(c, "id");
      if (id) return { json: { messages: m && id === m.id ? [m] : [] } };
      return { json: { messages: m ? [m] : [] } };
    });
  }

  it("shows the header, an inert body, the lifecycle, the untrusted-content notice (BI-3, BI-6) and reads with id= and include_read, nothing else", async () => {
    const net = one(msg);
    renderApp(`/bus/${msg.id}`);
    const title = await screen.findByRole("heading", { level: 1 });
    const article = title.closest("article")!;
    expect(article.querySelector("img, script")).toBeNull();
    expect(title.textContent).not.toMatch(/\u202E/);
    expect(title).toHaveTextContent('<img src=x onerror="window.__pwned=1">');
    expect((window as unknown as { __pwned?: number }).__pwned).toBeUndefined();
    expect(within(article).getByTestId("bus-untrusted")).toHaveTextContent("written by another project or agent");
    const body = within(article).getByRole("group", { name: "Message body" });
    expect(body).toHaveTextContent("javascript:alert(1)");
    expect(within(body).queryByRole("link", { name: /javascript/ })).toBeNull();
    expect(body.querySelector('a[href^="javascript:"]')).toBeNull();
    expect(within(body).getByRole("link", { name: /Open \(docs\.example\.com\)/ })).toBeInTheDocument();
    expect(within(body).getByLabelText("Code")).toHaveTextContent("rm -rf ~");
    expect(["\u202E", "\u200B", "\u0007"].filter((c) => body.textContent!.includes(c))).toEqual([]);
    const life = within(article).getByRole("heading", { name: "Lifecycle" }).closest("section")!;
    for (const t of ["Claimed by", "worker", "Lease until", "Lease expired (derived)", "Attempts", "2", "Last error", "timed out"]) expect(life).toHaveTextContent(t);
    expect(within(article).getByRole("button", { name: "Copy id" })).toBeInTheDocument();
    expect(within(article).getByText(`opskit bus get ${msg.id}`)).toBeInTheDocument();
    const detail = net.calls.filter((c) => param(c, "id"));
    expect(detail).toHaveLength(1);
    expect(param(detail[0]!, "include_read")).toBe("true");
    expect(net.calls.every((c) => c.method === "GET")).toBe(true); // BI-2: opening a message changes nothing server-side
  });

  it("the notice fails closed: an unknown or odd kind carries it too", async () => {
    one(makeMessage("u", { kind: "Alert-x" }));
    renderApp(`/bus/${FIXTURE_MARKER}-msg-u`);
    expect(await screen.findByTestId("bus-untrusted")).toBeInTheDocument();
  });

  it("a note carries no untrusted-content notice; an absent field is omitted with its label", async () => {
    one(makeMessage("n", { kind: "note", body: "" }));
    renderApp(`/bus/${FIXTURE_MARKER}-msg-n`);
    const title = await screen.findByRole("heading", { level: 1 });
    const article = title.closest("article")!;
    expect(within(article).queryByTestId("bus-untrusted")).toBeNull();
    expect(within(article).queryByRole("heading", { name: "Message" })).toBeNull();
    expect(within(article).getByText("Nothing has acted on this message yet.")).toBeInTheDocument();
    expect(article).not.toHaveTextContent("Attempts");
  });

  it("missing or purged: says so", async () => {
    one(null);
    renderApp("/bus/gone-1");
    expect(await screen.findByText("Message not found or already purged.")).toBeInTheDocument();
  });

  it("opens from the list, keeps the filters in the address, and Esc goes back to the inbox", async () => {
    bus((c) => {
      const id = param(c, "id");
      return { json: { messages: id ? [msg] : [msg] } };
    });
    const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime });
    renderApp("/bus?status=all");
    await screen.findByRole("table", { name: /Bus messages/ });
    await user.click(within(rowsOf()[0]!).getByRole("link"));
    expect(window.location.pathname).toBe(`/bus/${encodeURIComponent(msg.id)}`);
    expect(window.location.search).toBe("?status=all");
    await screen.findByRole("heading", { level: 1 });
    await user.keyboard("{Escape}");
    await waitFor(() => expect(window.location.pathname).toBe("/bus"));
    expect(window.location.search).toBe("?status=all");
  });

  it("opened by a click that focuses the list's scrollable region and not the link, as Safari does, Esc still goes back", async () => {
    bus(() => ({ json: { messages: [msg] } }));
    const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime });
    renderApp("/bus?status=all");
    await screen.findByRole("table", { name: /Bus messages/ });
    screen.getByRole("region", { name: /Bus messages/ }).focus();
    fireEvent.click(within(rowsOf()[0]!).getByRole("link"));
    await waitFor(() => expect(screen.getByRole("heading", { level: 1 })).toHaveFocus());
    await user.keyboard("{Escape}");
    await waitFor(() => expect(window.location.pathname).toBe("/bus"));
  });
});

describe("untrusted list text (X-17)", () => {
  it("renders hostile subjects, kinds, projects and machine ids as truncated inert text", async () => {
    const hostile = "<img src=x onerror=1>" + "x".repeat(200) + "\u202E";
    bus(() => ({ json: { messages: [makeMessage("h", { subject: hostile, kind: "<b>k</b>", from_project: "<i>p</i>", machine_id: "m\u202E$(id)", created_at: ago(hours(1)) })] } }));
    renderApp("/bus");
    const t = await screen.findByRole("table", { name: /Bus messages/ });
    expect(t.querySelector("img, b, i")).toBeNull();
    const link = within(t).getByRole("link");
    expect(Array.from(link.textContent!).length).toBeLessThanOrEqual(81);
    expect(link.querySelector("bdi")).toHaveAttribute("title");
    expect(t.textContent).not.toMatch(/\u202E/);
  });
});
