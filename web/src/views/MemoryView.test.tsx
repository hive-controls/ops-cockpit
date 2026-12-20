import { act, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { FakeEventSource, mockNetwork, type Call } from "../../tests/network";
import { exampleFleet, FIXTURE_MARKER, FULL_META, makeEntry, makeHit, metaWith, NOW } from "../../tests/fixtures";
import { renderApp } from "../../tests/render";
import type { FleetMemoryHit, MemoryEntry } from "../generated/cockpitapi";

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
const error = (status: number, msg: string, hint = "", headers?: Record<string, string>) => ({ status, json: { error: msg, hint }, headers });

interface Setup {
  hits?: FleetMemoryHit[];
  entries?: MemoryEntry[];
  search?: (c: Call) => ReturnType<Parameters<typeof mockNetwork>[0][string] & ((c: Call) => unknown)> | { status?: number; json?: unknown; headers?: Record<string, string> };
  meta?: unknown;
}
function memory(s: Setup = {}) {
  const entries = new Map((s.entries ?? []).map((e) => [e.id, e]));
  const net = mockNetwork({
    "GET /v1/meta": { json: s.meta ?? FULL_META },
    "GET /v1/fleet/nodes": { json: { nodes: exampleFleet() } },
    "GET /v1/fleet-events/stream": streamGone,
    "GET /v1/memory/search": (c) => (s.search ? (s.search(c) as never) : { json: { results: s.hits ?? [] } }),
  });
  for (const e of entries.values()) net.set(`GET /v1/memory/${encodeURIComponent(e.id)}`, { json: e });
  return net;
}
const searches = (net: ReturnType<typeof memory>) => net.calls.filter((c) => c.url.startsWith("/v1/memory/search"));
const param = (c: Call, k: string) => new URL(c.url, "http://x").searchParams.get(k);
const box = () => screen.getByRole("searchbox", { name: "Search memory" });
const live = () => screen.getByTestId("live-region");
// The shell also has a Search button (the palette); this is the form's.
const searchButton = () => within(screen.getByRole("search", { name: "Search memory" })).getByRole("button", { name: "Search" });

describe("before any search (MS-8, MS-1)", () => {
  it("states the scope, offers examples that fill the box without running them, shows the command, and lists nothing", async () => {
    const net = memory({ hits: [makeHit("a")] });
    const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime });
    renderApp("/memory");
    expect(await screen.findByRole("heading", { level: 1, name: "Memory" })).toBeInTheDocument();
    expect(screen.getByTestId("memory-mode")).toHaveTextContent("Keyword");
    const panel = screen.getByTestId("memory-before");
    expect(panel).toHaveTextContent("Keyword match only, not semantic.");
    expect(panel).toHaveTextContent("Searches titles, summaries and bodies of entries pushed from workstations to this server.");
    expect(screen.getByText('opskit memory search "<query>" --fleet')).toBeInTheDocument();
    expect(screen.queryByRole("list", { name: "Results" })).toBeNull();
    expect(panel).not.toHaveTextContent(/no entries|empty/i);
    await user.click(within(panel).getByRole("button", { name: "model tier" }));
    expect(box()).toHaveValue("model tier");
    expect(searches(net)).toHaveLength(0);
  });

  it("an empty query is refused in the field, focused, and never sent", async () => {
    const net = memory();
    const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime });
    renderApp("/memory");
    await screen.findByRole("heading", { level: 1, name: "Memory" });
    await user.type(box(), "   ");
    await user.click(searchButton());
    expect(screen.getByRole("alert")).toHaveTextContent("Enter a word or phrase to search for.");
    expect(box()).toHaveAttribute("aria-invalid", "true");
    expect(box()).toHaveFocus();
    expect(searches(net)).toHaveLength(0);
  });
});

describe("searching", () => {
  it("MS-4/MS-7: sends q, limit and repo, lists hits in server order with no score, and the address holds the search", async () => {
    const net = memory({ hits: [makeHit("a", { title: "Pin reviewer agents to the high tier", summary: "Pin reviewer agents to the high tier", narrative: "Reviewers run on the high tier only.", tags: ["tier", "agents"] }), makeHit("b", { score: 1.1, created_at: undefined, kind: undefined, machine_label: undefined, machine_id: "m-2" })] });
    const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime });
    renderApp("/memory");
    await screen.findByRole("heading", { level: 1, name: "Memory" });
    await user.type(box(), "model tier");
    await user.type(screen.getByLabelText("Repo"), "example-app");
    await user.selectOptions(screen.getByLabelText("Results"), "25");
    await user.click(searchButton());
    const list = await screen.findByRole("list", { name: "Results" });
    expect(window.location.search).toBe("?q=model+tier&repo=example-app&limit=25");
    const [call] = searches(net);
    expect([param(call!, "q"), param(call!, "repo"), param(call!, "limit")]).toEqual(["model tier", "example-app", "25"]);
    const items = within(list).getAllByRole("listitem").filter((li) => li.matches("li.result"));
    expect(items).toHaveLength(2);
    expect(items[0]).toHaveTextContent("Pin reviewer agents to the high tier");
    expect(items[0]).toHaveTextContent("Reviewers run on the high tier only.");
    expect(items[0]).toHaveTextContent("decision");
    expect(items[0]).toHaveTextContent("workstation-a");
    expect(items[0]).toHaveTextContent("agents");
    expect(items[1]).toHaveTextContent("m-2"); // no label: the id
    expect(items[1]).not.toHaveTextContent("decision"); // absent fields are omitted, not blanked
    expect(screen.getByTestId("memory-summary")).toHaveTextContent("2 keyword results for “model tier”, ordered by keyword rank");
    // The score lives only inside the closed "Ranking details" disclosure (MS-4).
    expect(within(list).queryByText(/score|3\.2|%/)).toBeNull();
    expect(screen.getByText(/score 3\.20/)).not.toBeVisible();
    // Parity (UI spec 1.2): the same search as a terminal command, in the placeholder form for a phrase that is not command-safe.
    expect(screen.getByText('opskit memory search "<query>" --fleet --project example-app --limit 25')).toBeInTheDocument();
    // Fewer hits than the limit: no "raise the limit" footer.
    expect(screen.queryByText(/Showing the top/)).toBeNull();
  });

  it("MS-8: one polite announcement per completed search, none for a later refetch", async () => {
    const net = memory({ hits: [makeHit("a"), makeHit("b")] });
    const { queryClient } = renderApp("/memory?q=tier");
    await screen.findByRole("list", { name: "Results" });
    await waitFor(() => expect(live()).toHaveTextContent("2 keyword results for “tier”, ordered by keyword rank"));
    const said = live().textContent;
    // A refetch (a wake, focus, Refresh now) runs the search again and says nothing: announce() would flip the text.
    await act(async () => void (await queryClient.invalidateQueries({ queryKey: ["memory", "search"] })));
    expect(searches(net)).toHaveLength(2);
    expect(live().textContent).toBe(said);
  });

  it("searching again with nothing changed runs the search again and announces again", async () => {
    const net = memory({ hits: [makeHit("a")] });
    const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime });
    renderApp("/memory?q=tier");
    await screen.findByRole("list", { name: "Results" });
    await waitFor(() => expect(live()).toHaveTextContent("1 keyword result for “tier”"));
    const said = live().textContent;
    act(() => void vi.advanceTimersByTime(5_000)); // the fixture clock only moves when told to
    await user.click(searchButton());
    await waitFor(() => expect(searches(net)).toHaveLength(2));
    await waitFor(() => expect(live().textContent).not.toBe(said));
    expect(live()).toHaveTextContent("1 keyword result for “tier”");
  });

  it("stream down: results stay usable and are stamped 'as of {time}'", async () => {
    memory({ hits: [makeHit("a")] });
    renderApp("/memory?q=tier");
    await screen.findByRole("list", { name: "Results" });
    expect(screen.getByTestId("memory-summary")).not.toHaveTextContent(/as of/);
    act(() => FakeEventSource.last!.fail());
    await screen.findByText(/Live updates paused — refreshing every 60 seconds\./);
    expect(screen.getByTestId("memory-summary")).toHaveTextContent(/as of/);
  });

  it("shows the footer when the count reached the limit", async () => {
    memory({ hits: Array.from({ length: 10 }, (_, i) => makeHit(`h${i}`)) });
    renderApp("/memory?q=tier");
    expect(await screen.findByText(/Showing the top 10; raise the number of results for more\./)).toBeInTheDocument();
  });

  it("no hits: says so for this query, with the filters as removable chips; nothing claims the server holds no entries", async () => {
    memory({ hits: [] });
    const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime });
    renderApp("/memory?q=zzz&repo=example-app");
    expect(await screen.findByText("No keyword matches for “zzz”.")).toBeInTheDocument();
    expect(screen.getByTestId("memory-none")).not.toHaveTextContent(/no entries|empty/i);
    expect(screen.getByTestId("memory-mode")).toHaveTextContent("Keyword");
    await user.click(screen.getByRole("button", { name: "Repo: example-app — remove filter" }));
    expect(window.location.search).toBe("?q=zzz");
  });

  it("a query the server refuses (400) shows the server's words, no Retry, and keeps the query", async () => {
    const net = memory({ search: () => error(400, "q has more than 32 distinct words", "shorten the query") });
    renderApp("/memory?q=one+two");
    const refused = await screen.findByTestId("memory-refused");
    expect(refused).toHaveTextContent("The server did not accept this search.");
    expect(refused).toHaveTextContent("q has more than 32 distinct words");
    expect(refused).toHaveTextContent("shorten the query");
    expect(within(refused).queryByRole("button")).toBeNull();
    expect(box()).toHaveValue("one two");
    expect(searches(net)).toHaveLength(1);
  });

  it("503 with Retry-After says when it can be retried, holds Retry, and does not retry by itself", async () => {
    const net = memory({ search: () => error(503, "too many searches at once", "try again in a moment", { "Retry-After": "7" }) });
    renderApp("/memory?q=tier");
    expect(await screen.findByText(/The server is busy\./)).toBeInTheDocument();
    expect(screen.getByText(/You can try again in 7 s\./)).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Retry" })).toBeDisabled();
    await new Promise((r) => setTimeout(r, 50));
    expect(searches(net)).toHaveLength(1);
  });

  it("a failed refetch keeps the last results on screen, marked", async () => {
    let n = 0;
    memory({ search: () => (n++ === 0 ? { json: { results: [makeHit("a")] } } : { networkError: true }) });
    const { queryClient } = renderApp("/memory?q=tier");
    await screen.findByRole("list", { name: "Results" });
    await act(async () => void (await queryClient.invalidateQueries({ queryKey: ["memory", "search"] })));
    expect(await screen.findByRole("alert")).toHaveTextContent("Could not load memory results (GET /v1/memory/search → network error)");
    expect(screen.getByRole("list", { name: "Results" })).toBeInTheDocument();
  });

  it("a server without memory.search.fts says the mechanism is absent instead of showing an error", async () => {
    const net = memory({ meta: metaWith(["fleet.nodes", "memory", "stream.typed"]) });
    renderApp("/memory?q=tier");
    expect(await screen.findByText("Keyword search is absent on this server.")).toBeInTheDocument();
    expect(screen.queryByRole("alert")).toBeNull();
    expect(screen.getByTestId("memory-mode")).toHaveTextContent("Absent");
    expect(searches(net)).toHaveLength(0);
  });
});

describe("a truncated hit leads to the full entry", () => {
  it("says it was shortened, and the entry route loads the whole text from GET /v1/memory/{id}", async () => {
    const long = "word ".repeat(400);
    const hit = makeHit("long", { title: "A long entry", truncated: true, body: long.slice(0, 200) });
    const full = makeEntry("long", { title: "A long entry", body: long });
    const net = memory({ hits: [hit], entries: [full] });
    const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime });
    renderApp("/memory?q=word");
    const row = (await screen.findByRole("list", { name: "Results" })).querySelector("li.result")!;
    expect(row).toHaveTextContent("Shortened in this list");
    expect(row).toHaveTextContent("Open the entry to read the full text.");
    await user.click(within(row as HTMLElement).getByRole("link", { name: "A long entry" }));
    expect(window.location.pathname).toBe(`/memory/${FIXTURE_MARKER}-mem-long`);
    expect(window.location.search).toBe("?q=word");
    expect(await screen.findByRole("heading", { level: 1, name: "A long entry" })).toBeInTheDocument();
    expect(net.count("GET", `/v1/memory/${FIXTURE_MARKER}-mem-long`)).toBe(1);
    const body = screen.getByRole("group", { name: "Body" });
    expect(body.textContent!.replace(/\s+/g, " ").trim()).toBe(long.trim().replace(/\s+/g, " ")); // all of it
    // The result list stays beside the open entry, with the open one marked.
    expect(screen.getByRole("link", { name: "A long entry", current: true })).toBeInTheDocument();
  });

  it("keyboard: arrows move between results, Enter opens one, Esc returns to the results", async () => {
    memory({ hits: [makeHit("a", { title: "First" }), makeHit("b", { title: "Second" })], entries: [makeEntry("b", { title: "Second" })] });
    const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime });
    renderApp("/memory?q=x");
    const first = await screen.findByRole("link", { name: "First" });
    first.focus();
    await user.keyboard("{ArrowDown}");
    const second = screen.getByRole("link", { name: "Second" });
    expect(second).toHaveFocus();
    expect(first).toHaveAttribute("tabindex", "-1");
    expect(second).toHaveAttribute("tabindex", "0");
    await user.keyboard("{Enter}");
    expect(await screen.findByRole("heading", { level: 1, name: "Second" })).toBeInTheDocument();
    await user.keyboard("{Escape}");
    await waitFor(() => expect(window.location.pathname).toBe("/memory"));
    expect(window.location.search).toBe("?q=x");
  });
});

describe("the entry", () => {
  const FULL: MemoryEntry = {
    id: `${FIXTURE_MARKER}-mem-full`,
    origin_id: "origin-1",
    content_hash: "abc123",
    title: "Pin reviewer agents",
    summary: "Pin reviewer agents",
    narrative: '{"decision":"pin","tier":"high"}',
    body: "Line one\n```sh\nopskit sync\n```\nSee https://docs.example.com/tiers for more.",
    repo: "example-app",
    project: "example-app",
    kind: "decision",
    top_type: "decision",
    machine_label: "workstation-a",
    machine_id: "m-1",
    created_at: "2026-12-10T12:00:00Z",
    tags: ["tier"],
  };

  it("MS-10: fields in the stated order, a JSON narrative as a Structured block, code with Copy, https links with their host, identifiers copyable", async () => {
    memory({ entries: [FULL] });
    renderApp(`/memory/${FULL.id}`);
    const title = await screen.findByRole("heading", { level: 1, name: "Pin reviewer agents" });
    const article = title.closest("article")!;
    const order = ["Kind", "Created", "Repo", "Project", "Machine", "Type"];
    const labels = within(article).getAllByRole("term").filter((t) => !t.closest(".identifiers")).map((t) => t.textContent);
    expect(labels.slice(0, order.length)).toEqual(order);
    expect(within(article).getByLabelText("Structured narrative")).toHaveTextContent('"decision": "pin"');
    expect(within(article).getByText("Structured: this narrative is JSON.")).toBeInTheDocument();
    expect(within(article).getByLabelText("Code")).toHaveTextContent("opskit sync");
    expect(within(article).getByRole("button", { name: "Copy code" })).toBeInTheDocument();
    const open = within(article).getByRole("link", { name: /Open \(docs\.example\.com\)/ });
    expect(open).toHaveAttribute("href", "https://docs.example.com/tiers");
    expect(open).toHaveAttribute("rel", "noopener noreferrer");
    expect(within(article).queryByRole("heading", { name: "Summary" })).toBeNull(); // the summary only repeats the title
    // Identifiers: id, origin id, content hash, each copyable.
    for (const l of ["Copy id", "Copy origin id", "Copy content hash"]) expect(within(article).getByRole("button", { name: l })).toBeInTheDocument();
    expect(within(article).getByText("opskit memory show " + FULL.id + " --fleet")).toBeInTheDocument();
    expect(within(article).getByRole("button", { name: "Copy link" })).toBeInTheDocument();
  });

  it("omits an absent field together with its label, and never shows a score", async () => {
    memory({ entries: [{ id: "bare", title: "Bare entry" }] });
    renderApp("/memory/bare");
    const title = await screen.findByRole("heading", { level: 1, name: "Bare entry" });
    const article = title.closest("article")!;
    expect(within(article).queryAllByRole("term").filter((t) => !t.closest(".identifiers"))).toHaveLength(0);
    expect(article).not.toHaveTextContent(/score|—/);
    expect(within(article).queryByRole("list", { name: "Tags" })).toBeNull();
  });

  it("a narrative that is not valid JSON falls back to text without an error (MS-9)", async () => {
    memory({ entries: [{ id: "n", title: "T", narrative: "{not json" }] });
    renderApp("/memory/n");
    expect(await screen.findByRole("group", { name: "Narrative" })).toHaveTextContent("{not json");
    expect(screen.queryByRole("alert")).toBeNull();
    expect(screen.queryByText(/Structured/)).toBeNull();
  });

  it("collapses a long body after 60 lines and expands it on request", async () => {
    const body = Array.from({ length: 100 }, (_, i) => `line ${i + 1}`).join("\n");
    memory({ entries: [{ id: "big", title: "Big", body }] });
    const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime });
    renderApp("/memory/big");
    const group = await screen.findByRole("group", { name: "Body" });
    expect(group).toHaveTextContent("line 60");
    expect(group).not.toHaveTextContent("line 61");
    await user.click(screen.getByRole("button", { name: "Show all 100 lines" }));
    expect(screen.getByRole("group", { name: "Body" })).toHaveTextContent("line 100");
  });

  it("collapses one long unbroken line by length too, with the same control, and expands it on request", async () => {
    const token = "x".repeat(20_000);
    memory({ entries: [{ id: "wide", title: "Wide", body: token }] });
    const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime });
    renderApp("/memory/wide");
    const group = await screen.findByRole("group", { name: "Body" });
    expect(group.textContent!.replace(/Show all.*$/, "").length).toBeLessThan(8100);
    expect(group.textContent).not.toContain("x".repeat(8001));
    await user.click(screen.getByRole("button", { name: "Show all 20,000 characters" }));
    expect(screen.getByRole("group", { name: "Body" }).textContent).toContain(token);
    expect(screen.getByRole("button", { name: "Show less" })).toBeInTheDocument();
  });

  it("keeps zero-width joiners in a displayed body (emoji families, Persian) while still dropping other format characters", async () => {
    memory({ entries: [{ id: "zw", title: "ZW", body: "👨\u200D👩\u200D👧 می\u200Cخواهم a\u200Bb\u202Ec" }] });
    renderApp("/memory/zw");
    const group = await screen.findByRole("group", { name: "Body" });
    expect(group.textContent).toContain("👨\u200D👩\u200D👧 می\u200Cخواهم abc");
  });

  it("404: 'This entry no longer exists or you may not read it.'", async () => {
    mockNetwork({
      "GET /v1/meta": { json: FULL_META },
      "GET /v1/memory/gone": error(404, "not found"),
      "GET /v1/fleet/nodes": { json: { nodes: [] } },
      "GET /v1/fleet-events/stream": streamGone,
    });
    renderApp("/memory/gone");
    expect(await screen.findByText("This entry no longer exists or you may not read it.")).toBeInTheDocument();
  });

  it("MS-6: a superseded entry shows the banner with a working link; a missing successor says so", async () => {
    const old = makeEntry("old", { title: "Old decision", superseded_by: "new-1" });
    const net = memory({ entries: [old, makeEntry("new", { id: "new-1", title: "New decision" })] });
    const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime });
    const { unmount } = renderApp(`/memory/${old.id}?q=tier&repo=example-app`);
    const banner = await screen.findByTestId("memory-superseded");
    // The link keeps the search: following it does not lose the results beside the entry.
    await waitFor(() => expect(within(banner).getByRole("link", { name: "New decision" })).toHaveAttribute("href", "/memory/new-1?q=tier&repo=example-app"));
    await user.click(within(banner).getByRole("link", { name: "New decision" }));
    expect(await screen.findByRole("heading", { level: 1, name: "New decision" })).toBeInTheDocument();
    expect(window.location.search).toBe("?q=tier&repo=example-app");
    unmount();
    net.set("GET /v1/memory/new-1", error(404, "not found"));
    renderApp(`/memory/${old.id}`);
    expect(await screen.findByText(/Successor not found/)).toBeInTheDocument();
  });

  it("a hit marked superseded says so in the list", async () => {
    memory({ hits: [makeHit("a", { superseded_by: "x" })] });
    renderApp("/memory?q=a");
    expect(await screen.findByText("Superseded")).toBeInTheDocument();
  });
});

describe("untrusted text (MS-5, X-17)", () => {
  const HOSTILE = {
    id: "hostile",
    title: 'Pwn <img src=x onerror="window.__pwned=1"> \u202Eevil',
    summary: '<script>window.__pwned=2</script> [link](javascript:alert(1))',
    narrative: "<b>bold</b> javascript:alert(1)",
    body: '<a href="javascript:alert(3)">click</a>\n<img src=x onerror="window.__pwned=4">\u202E\u200Bhidden\u0007 data:text/html,<script>1</script>',
    repo: "<i>repo</i>",
    tags: ["<img src=x onerror=1>"],
    machine_label: "has spaces & $(id)",
  } satisfies MemoryEntry;

  it("renders as inert text: no element from content, no javascript: link, control and bidi characters gone", async () => {
    memory({ entries: [HOSTILE], hits: [{ ...HOSTILE, score: 1 }] });
    const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime });
    renderApp("/memory?q=pwn");
    await screen.findByRole("list", { name: "Results" });
    await user.click(screen.getAllByRole("link", { name: /Pwn/ })[0]!);
    await screen.findByRole("heading", { level: 1 });
    const main = screen.getByRole("main");
    expect(main.querySelector("img, script, b, i")).toBeNull();
    expect(main.querySelector('a[href^="javascript:"], a[href^="data:"]')).toBeNull();
    expect((window as unknown as { __pwned?: number }).__pwned).toBeUndefined();
    expect(["\u202E", "\u200B", "\u0007"].filter((c) => main.textContent!.includes(c))).toEqual([]);
    expect(main).toHaveTextContent('<img src=x onerror="window.__pwned=4">');
    expect(main).toHaveTextContent("javascript:alert(3)");
  });

  it("MS-11/X-16: a hostile query never reaches a copied command", async () => {
    memory({ hits: [makeHit("a")] });
    const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime });
    renderApp("/memory");
    await screen.findByRole("heading", { level: 1, name: "Memory" });
    await user.type(box(), 'x"; rm -rf ~ #{Enter}');
    await screen.findByRole("list", { name: "Results" });
    for (const code of document.querySelectorAll("code.terminal__code")) expect(code.textContent).not.toMatch(/rm -rf|\$\(|`/);
  });
});
