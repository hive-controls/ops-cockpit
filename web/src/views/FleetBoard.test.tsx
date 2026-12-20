import { act, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { FakeEventSource, mockNetwork } from "../../tests/network";
import { ago, check, doctor, exampleFleet, FIXTURE_MARKER, FULL_META, hours, makeNode, minutes, NOW } from "../../tests/fixtures";
import { renderApp } from "../../tests/render";
import type { Node } from "../generated/cockpitapi";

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
function board(nodes: Node[]) {
  return mockNetwork({
    "GET /v1/meta": { json: FULL_META },
    "GET /v1/fleet/nodes": { json: { nodes } },
    "GET /v1/fleet-events/stream": streamGone,
  });
}
const table = async () => screen.findByRole("table", { name: /Machines/ });
const rowsOf = (t: HTMLElement) => within(t).getAllByRole("row").slice(1); // drop the header row
const cardsOf = () => within(screen.getByRole("list", { name: "Machines" })).getAllByRole("listitem");
const names = (t: HTMLElement) => rowsOf(t).map((r) => within(r).getByRole("rowheader").querySelector("a")?.textContent);

describe("Fleet Board: the spec's example fleet", () => {
  it("summarises, sorts problems first, and shows each fact in its column", async () => {
    board(exampleFleet());
    renderApp("/fleet");
    const t = await table();
    expect(screen.getByTestId("summary")).toHaveTextContent("3 machines · 1 failing · 1 stale · 1 update available");
    expect(names(t)).toEqual(["Build host", "workstation-b", "workstation-a"]); // fail, stale, then the rest (FB-12)

    const [build, stale, ok] = rowsOf(t);
    // Build host: two failures and a warning, data 12 min old, last contact 1 min
    expect(build).toHaveTextContent("2 fail");
    expect(build).toHaveTextContent("1 warn");
    expect(build).toHaveTextContent("0.1.0 (a1b2c3d)");
    expect(build).toHaveTextContent("Current");
    expect(build).toHaveTextContent(/12\s?min/);
    expect(within(build!).getByRole("rowheader")).toHaveTextContent("cockpit-fixture-build-01"); // the id sits beneath the label
    // workstation-b: STALE with the word, its age and its last contact (FB-2)
    expect(stale).toHaveTextContent(/STALE — data 5\s?hr old/);
    expect(stale).toHaveTextContent(/2\s?min/); // last contact
    expect(stale).not.toHaveTextContent("Healthy");
    expect(stale).toHaveTextContent("0.1.0-rc1");
    // workstation-a: healthy, update available
    expect(ok).toHaveTextContent("Healthy");
    expect(ok).toHaveTextContent("1 skipped");
    expect(ok).toHaveTextContent("Update available 0.2.0");
    expect(ok).toHaveTextContent("(releases.example.com)");
    expect(within(ok!).getByRole("link", { name: /Release notes/ })).toHaveAttribute("href", "https://releases.example.com/ops-kit/0.2.0");
    expect(within(ok!).getByRole("link", { name: /Release notes/ })).toHaveAttribute("rel", "noopener noreferrer");
  });

  it("FB-7: the skew line names its exact inputs, and leaves stale machines out of it", async () => {
    board(exampleFleet());
    renderApp("/fleet");
    await table();
    const skew = screen.getByTestId("skew");
    expect(skew).toHaveTextContent("Derived");
    // The stale machine runs rc1, but stale data is excluded: both fresh machines are on 0.1.0.
    expect(skew).toHaveTextContent("All 2 on 0.1.0.");
    expect(skew).toHaveTextContent("from 2 fresh machines that report a kit version; left out: 1 stale, 0 not reported, 0 without a version");
  });

  it("FB-7: a real skew reads '2 of 3 on 0.1.0; 1 on 0.1.0-rc1'", async () => {
    board([
      makeNode("a", { label: "a1" }),
      makeNode("b", { label: "b1" }),
      makeNode("c", { label: "c1", version: "0.1.0-rc1" }),
    ]);
    renderApp("/fleet");
    await table();
    const skew = screen.getByTestId("skew");
    expect(skew).toHaveTextContent("Kit versions differ: 2 of 3 on 0.1.0; 1 on 0.1.0-rc1.");
    expect(skew).toHaveTextContent("from 3 fresh machines that report a kit version");
  });

  it("FB-8: the table is captioned, sorting is announced with aria-sort, and sort state is in the URL", async () => {
    board(exampleFleet());
    const user = userEvent.setup();
    renderApp("/fleet");
    const t = await table();
    expect(within(t).getByText(/problems first/)).toBeInTheDocument(); // the caption
    const health = within(t).getByRole("columnheader", { name: /Health/ });
    expect(health).toHaveAttribute("aria-sort", "ascending"); // the default
    const version = within(t).getByRole("columnheader", { name: /Kit version/ });
    expect(version).toHaveAttribute("aria-sort", "none");
    await user.click(within(version).getByRole("button", { name: /Kit version/ }));
    await waitFor(() => expect(within(t).getByRole("columnheader", { name: /Kit version/ })).toHaveAttribute("aria-sort", "ascending"));
    expect(health).toHaveAttribute("aria-sort", "none");
    expect(window.location.search).toBe("?sort=version&dir=asc");
    expect(names(t)).toEqual(["Build host", "workstation-a", "workstation-b"]); // 0.1.0, 0.1.0, 0.1.0-rc1 (ties by name)
    await user.click(within(within(t).getByRole("columnheader", { name: /Kit version/ })).getByRole("button"));
    await waitFor(() => expect(within(t).getByRole("columnheader", { name: /Kit version/ })).toHaveAttribute("aria-sort", "descending"));
    expect(window.location.search).toBe("?sort=version&dir=desc");
  });

  it("FB-8: phone cards carry every field the table row does", async () => {
    board(exampleFleet());
    renderApp("/fleet");
    const t = await table();
    const cards = cardsOf();
    expect(cards).toHaveLength(3);
    const labels = ["Health", "Data age", "Kit version", "Update", "Last contact"];
    for (const [i, card] of cards.entries()) {
      const terms = within(card).getAllByRole("term").map((x) => x.textContent);
      for (const l of labels) expect(terms).toContain(l);
      // The same text the row shows for each of these facts.
      const row = rowsOf(t)[i]!;
      for (const frag of ["Healthy", "STALE", "fail", "Update available", "Current"]) {
        if (row.textContent!.includes(frag)) expect(card.textContent).toContain(frag);
      }
    }
    expect(cards.map((c) => within(c).getAllByRole("link")[0]!.textContent)).toEqual(["Build host", "workstation-b", "workstation-a"]);
  });

  it("last contact is liveness: shown as 'Last contact', never worded or styled as health", async () => {
    board([makeNode("a", { label: "alpha", lastSeenAgoMs: hours(40), doctor: doctor([check("x", "pass", "live")]) })]);
    renderApp("/fleet");
    const t = await table();
    const [row] = rowsOf(t);
    expect(within(t).getByRole("columnheader", { name: /Last contact/ })).toBeInTheDocument();
    expect(row).toHaveTextContent("Healthy"); // an old last_seen with fresh inventory is still healthy and not stale
    expect(row).not.toHaveTextContent(/STALE/);
    const cell = within(row!).getAllByRole("cell").at(-1)!;
    expect(cell.querySelector(".chip")).toBeNull(); // no chip, no colour state
  });
});

describe("Fleet Board: honest states", () => {
  it("FB-1: a machine without doctor is Not reported and never Healthy", async () => {
    board([makeNode("a", { label: "alpha" })]);
    renderApp("/fleet");
    const t = await table();
    const [row] = rowsOf(t);
    expect(row).toHaveTextContent("Not reported");
    expect(row).toHaveTextContent("This machine's push has no doctor summary");
    expect(row).not.toHaveTextContent("Healthy");
    expect(row).not.toHaveTextContent(/0 fail/);
    expect(screen.getByTestId("summary")).toHaveTextContent("1 not reported");
  });

  it("FB-3: update column per state", async () => {
    board([
      makeNode("never", { label: "n1", update: null, doctor: doctor([check("x", "pass", "live")]) }),
      makeNode("nochecked", { label: "n2", update: { checked_at: "", update_available: false }, doctor: doctor([check("x", "pass", "live")]) }),
      makeNode("pre", { label: "n3", update: { checked_at: ago(1000), update_available: true, latest_version: "0.3.0-rc1", prerelease: true, release_url: "http://insecure.example.com/x" }, doctor: doctor([check("x", "pass", "live")]) }),
      makeNode("noinv", { label: "n4", receivedAgoMs: null }),
    ]);
    renderApp("/fleet");
    const t = await table();
    const byName = (n: string) => rowsOf(t).find((r) => within(r).getByRole("rowheader").textContent!.startsWith(n))!;
    expect(byName("n1")).toHaveTextContent("No update information");
    expect(byName("n2")).toHaveTextContent("No update information"); // never "Current" without checked_at
    expect(byName("n2")).not.toHaveTextContent("Current");
    expect(byName("n3")).toHaveTextContent("Update available 0.3.0-rc1");
    expect(byName("n3")).toHaveTextContent("prerelease");
    expect(within(byName("n3")).queryByRole("link", { name: /Release notes/ })).toBeNull(); // http link is not offered
    expect(byName("n4")).toHaveTextContent("Not reported");
  });

  it("FB-11: one failure and no warning is not Healthy and is counted in the header", async () => {
    board([makeNode("a", { label: "alpha", doctor: doctor([check("x", "fail", "absent"), check("y", "pass", "live")]) })]);
    renderApp("/fleet");
    const t = await table();
    expect(rowsOf(t)[0]).toHaveTextContent("1 fail");
    expect(rowsOf(t)[0]).not.toHaveTextContent("Healthy");
    expect(screen.getByTestId("summary")).toHaveTextContent("1 machine · 1 failing");
  });

  it("FB-12: stale rows keep full-contrast text: a class for hatch, never opacity", async () => {
    board(exampleFleet());
    renderApp("/fleet");
    const t = await table();
    const stale = rowsOf(t)[1]!;
    expect(stale).toHaveClass("row--stale");
    expect(stale.getAttribute("class")).not.toMatch(/opacity|dim/);
  });

  it("FB-4: no DOM text matches a filesystem path, even when a reporter sends path-like values", async () => {
    const n = makeNode("a", { label: "alpha", doctor: doctor([check("x", "pass", "live")]) });
    // A misbehaving reporter: fields the contract does not have.
    (n.inventory as unknown as Record<string, unknown>).workdir = "/opt/example/projects";
    (n.inventory as unknown as Record<string, unknown>).repos = [{ slug: "example-app", exists: true, root: "D:\\example\\code\\example-app" }];
    (n.inventory as unknown as Record<string, unknown>).overlays = [{ name: "o", enabled: true, exists: true, path: "/mnt/example/overlay" }];
    const net = board([n]);
    net.set(`GET /v1/fleet/nodes/${encodeURIComponent(n.machine_id)}`, { json: n });
    const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime });
    renderApp("/fleet");
    await table();
    await user.click(screen.getAllByRole("link", { name: "alpha" })[0]!);
    await screen.findByRole("heading", { level: 1, name: "alpha" });
    const text = document.body.textContent ?? "";
    expect(text).not.toMatch(/\/opt\/example|D:\\|\/mnt\/example/);
    // And nothing path-shaped at all: a drive path, or an absolute path of two or more segments.
    expect(text).not.toMatch(/(?:^|[\s"'(])(?:[A-Za-z]:\\|(?:\/[\w.-]+){2,})/);
    expect(text).toContain("example-app"); // the slug is shown, the path is not
  });

  it("FB-10: labels render inert, isolated and truncated; the id is never truncated", async () => {
    const hostile = makeNode("a", { label: `<img src=x onerror=alert(1)>\u202E${"x".repeat(200)}`, doctor: doctor([check("x", "pass", "live")]) });
    board([hostile]);
    renderApp("/fleet");
    const t = await table();
    const link = within(t).getByRole("link");
    expect(t.querySelector("img")).toBeNull();
    expect(link.querySelector("bdi")).not.toBeNull();
    expect(Array.from(link.textContent!)).toHaveLength(41);
    expect(link.textContent).not.toContain("\u202E");
    expect(link.querySelector("bdi")!.getAttribute("aria-label")).toContain("<img src=x onerror=alert(1)>");
    expect(within(t).getByText(hostile.machine_id)).toBeInTheDocument();
  });
});

describe("Fleet Board: shared states", () => {
  it("first run: says what populates the board, with copyable commands in placeholder form (FB-9)", async () => {
    board([]);
    const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime });
    renderApp("/fleet");
    expect(await screen.findByText("No machines have reported yet.")).toBeInTheDocument();
    expect(screen.queryByRole("table")).toBeNull();
    const text = document.body.textContent ?? "";
    expect(text).toContain("set cockpit.machine_id to <machine-id> in profile.yaml"); // a sentence naming the key, not a command
    expect(text).not.toContain("--machine-id"); // the kit has no such flag
    expect(screen.queryByRole("button", { name: /Copy command: .*machine/ })).toBeNull();
    const join = "opskit fleet join <overlay-url>";
    await user.click(screen.getByRole("button", { name: `Copy command: ${join}` }));
    expect(await navigator.clipboard.readText()).toBe(join);
    expect(screen.getByTestId("live-region")).toHaveTextContent("Copied");
    await user.click(screen.getByRole("button", { name: "Copy command: opskit daemon install" }));
    expect(await navigator.clipboard.readText()).toBe("opskit daemon install");
  });

  it("X-8: with the network blocked it shows an Error naming the request, and Retry recovers", async () => {
    const net = board(exampleFleet());
    net.set("GET /v1/fleet/nodes", { networkError: true });
    const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime });
    renderApp("/fleet");
    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("Could not load machines (GET /v1/fleet/nodes → network error). Nothing has loaded yet.");
    net.set("GET /v1/fleet/nodes", { json: { nodes: exampleFleet() } });
    await user.click(screen.getByRole("button", { name: "Retry" }));
    expect(await table()).toBeInTheDocument();
  });

  it("a failed refetch keeps the last good rows, marked, and names the last-good time", async () => {
    const net = board(exampleFleet());
    const { queryClient } = renderApp("/fleet");
    await table();
    net.set("GET /v1/fleet/nodes", { status: 502, json: { error: "upstream down", hint: "try later" } });
    await act(async () => void (await queryClient.invalidateQueries({ queryKey: ["fleet", "nodes"] })));
    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("Could not load machines (GET /v1/fleet/nodes → 502). Last loaded");
    expect(screen.getByText("upstream down")).toBeInTheDocument();
    expect(await table()).toBeInTheDocument(); // the rows are still there
  });

  it("403 says what the session cannot do; 429 counts down", async () => {
    const net = board([]);
    net.set("GET /v1/fleet/nodes", { status: 403, json: { error: "forbidden", hint: "" } });
    const { unmount } = renderApp("/fleet");
    expect(await screen.findByRole("alert")).toHaveTextContent("Your session cannot read machines.");
    unmount();
    net.set("GET /v1/fleet/nodes", { status: 429, json: { error: "slow down", hint: "" }, headers: { "Retry-After": "9" } });
    renderApp("/fleet");
    expect(await screen.findByRole("alert")).toHaveTextContent("You can try again in 9 s.");
  });

  it("a busy server (503 with Retry-After) is told like a rate limit: the wait is shown and Retry is held; without Retry-After it is an ordinary error", async () => {
    const net = board([]);
    net.set("GET /v1/fleet/nodes", { status: 503, json: { error: "the server's database is busy", hint: "try again in a moment" }, headers: { "Retry-After": "4" } });
    const { unmount } = renderApp("/fleet");
    expect(await screen.findByRole("alert")).toHaveTextContent("The server is busy. You can try again in 4 s.");
    expect(screen.getByRole("button", { name: "Retry" })).toBeDisabled();
    unmount();
    net.set("GET /v1/fleet/nodes", { status: 503, json: { error: "unavailable", hint: "" } });
    renderApp("/fleet");
    expect(await screen.findByRole("alert")).toHaveTextContent("Could not load machines (GET /v1/fleet/nodes → 503)");
  });

  it("stream down: views stay usable and are stamped 'as of {time}'", async () => {
    board(exampleFleet());
    renderApp("/fleet");
    await table();
    expect(screen.queryByText(/as of/)).toBeNull(); // Connecting: no stamp
    act(() => FakeEventSource.last!.fail());
    await screen.findByText(/Live updates paused — refreshing every 60 seconds\./);
    expect(screen.getByTestId("summary")).toHaveTextContent(/as of/);
    expect(await table()).toBeInTheDocument();
  });
});

describe("S2: one polite live region only", () => {
  it("a refetch marks the view busy but adds no second status/live region", async () => {
    const net = board(exampleFleet());
    const { queryClient } = renderApp("/fleet");
    await table();
    let release!: () => void;
    const gate = new Promise<void>((r) => (release = r));
    net.set("GET /v1/fleet/nodes", async () => {
      await gate;
      return { json: { nodes: exampleFleet() } };
    });
    await act(async () => {
      void queryClient.invalidateQueries({ queryKey: ["fleet", "nodes"] });
    });
    expect(await screen.findByText("Refreshing…")).toBeInTheDocument();
    expect(document.querySelector("[aria-busy='true']")).not.toBeNull();
    expect(document.querySelectorAll("[role='status'], [role='alert'], [aria-live]")).toHaveLength(1); // the app's one polite region
    release();
    await waitFor(() => expect(screen.queryByText("Refreshing…")).toBeNull());
  });
});

describe("Updated marker", () => {
  it("marks changed rows in text, and clears on the next click inside the view", async () => {
    const net = board(exampleFleet());
    const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime });
    const { queryClient } = renderApp("/fleet");
    await table();
    expect(screen.queryAllByText("Updated")).toHaveLength(0);
    const next = exampleFleet();
    next[2]!.doctor = doctor([check("kit.version", "fail", "absent")]);
    net.set("GET /v1/fleet/nodes", { json: { nodes: next } });
    await act(async () => void (await queryClient.invalidateQueries({ queryKey: ["fleet", "nodes"] })));
    expect((await screen.findAllByText("Updated")).length).toBeGreaterThan(0);
    await act(async () => void (await new Promise((r) => setTimeout(r, 10))));
    await user.click(screen.getByTestId("summary"));
    await waitFor(() => expect(screen.queryAllByText("Updated")).toHaveLength(0));
  });

  it("a refetch with no change does not mark, and last_seen alone is not a change", async () => {
    const net = board(exampleFleet());
    const { queryClient } = renderApp("/fleet");
    await table();
    const next = exampleFleet();
    next[0]!.last_seen = ago(0);
    net.set("GET /v1/fleet/nodes", { json: { nodes: next } });
    await act(async () => void (await queryClient.invalidateQueries({ queryKey: ["fleet", "nodes"] })));
    await table();
    expect(screen.queryAllByText("Updated")).toHaveLength(0);
  });
});

describe("Machine page", () => {
  const ws = () => exampleFleet()[0]!;
  function machine(node: Node, all: Node[] = exampleFleet()) {
    return mockNetwork({
      "GET /v1/meta": { json: FULL_META },
      "GET /v1/fleet/nodes": { json: { nodes: all } },
      [`GET /v1/fleet/nodes/${encodeURIComponent(node.machine_id)}`]: { json: node },
      "GET /v1/fleet-events/stream": streamGone,
    });
  }

  it("shows overview, checks with status and mechanism, repos, overlays and the commands to run", async () => {
    const node = ws();
    machine(node);
    renderApp(`/fleet/machines/${encodeURIComponent(node.machine_id)}`);
    expect(await screen.findByRole("heading", { level: 1, name: "Build host" })).toBeInTheDocument();
    expect(screen.getByText(node.machine_id, { selector: "code" })).toBeInTheDocument();
    const checks = screen.getByRole("table", { name: "Checks reported by this machine" });
    const rows = within(checks).getAllByRole("row").slice(1);
    // Failures first, then warnings, then passes.
    expect(rows.map((r) => within(r).getByRole("rowheader").textContent)).toEqual(["daemon", "hooks.git", "overlay.sync", "kit.version"]);
    expect(rows[0]).toHaveTextContent("Fail");
    expect(rows[0]).toHaveTextContent("Absent");
    expect(rows[1]).toHaveTextContent("Present, inert");
    expect(rows[2]).toHaveTextContent("Armed");
    expect(rows[3]).toHaveTextContent("Live");
    // Mechanism counts sit above the table.
    expect(screen.getByLabelText("Mechanism counts")).toHaveTextContent("1 live");
    expect(screen.getByRole("table", { name: "Repos enrolled on this machine" })).toHaveTextContent("Enrolled path missing");
    expect(screen.getByRole("table", { name: "Overlays on this machine" })).toHaveTextContent("Differs from 1 machine");
    // Details are not in the push: the command to run there, and the record command with the id.
    expect(screen.getByText("opskit doctor --board")).toBeInTheDocument();
    expect(screen.getByText(`opskit fleet nodes ${node.machine_id}`)).toBeInTheDocument();
  });

  it("FB-5: skip with mechanism absent shows Skipped, not Absent", async () => {
    const node = makeNode("a", { label: "alpha", doctor: doctor([check("fleet.trust", "skip", "absent"), check("x", "pass", "live")]) });
    machine(node, [node]);
    renderApp(`/fleet/machines/${encodeURIComponent(node.machine_id)}`);
    const checks = await screen.findByRole("table", { name: "Checks reported by this machine" });
    const skipped = within(checks).getByRole("row", { name: /fleet\.trust/ });
    expect(skipped).toHaveTextContent("Skipped");
    expect(skipped).not.toHaveTextContent("Absent");
    expect(screen.getByLabelText("Mechanism counts")).toHaveTextContent("0 absent"); // a skipped check is not counted as absent
  });

  it("FB-6: a new check id appears with no code change, and ids other fresh machines report are listed as not reported here", async () => {
    const a = makeNode("a", { label: "alpha", doctor: doctor([check("brand.new.check", "warn", "armed")]) });
    const b = makeNode("b", { label: "beta", doctor: doctor([check("brand.new.check", "pass"), check("only.on.b", "pass")]) });
    machine(a, [a, b]);
    renderApp(`/fleet/machines/${encodeURIComponent(a.machine_id)}`);
    expect(await screen.findByText("brand.new.check")).toBeInTheDocument();
    expect(await screen.findByText("only.on.b")).toBeInTheDocument();
    expect(screen.getByRole("heading", { name: "Not reported here" })).toBeInTheDocument();
  });

  it("no doctor data: Not reported, never zero counts", async () => {
    const a = makeNode("a", { label: "alpha" });
    machine(a, [a]);
    renderApp(`/fleet/machines/${encodeURIComponent(a.machine_id)}`);
    expect(await screen.findByText(/Not reported — this machine's push has no doctor summary/)).toBeInTheDocument();
    expect(screen.queryByRole("table", { name: /Checks/ })).toBeNull();
  });

  it("FB-9/X-16: a hostile machine id never reaches a command: the placeholder is displayed and copied", async () => {
    const hostileId = 'x"; rm -rf ~ #';
    const node: Node = { machine_id: hostileId, last_seen: ago(1000), label: "has spaces & $(id)" };
    mockNetwork({
      "GET /v1/meta": { json: FULL_META },
      "GET /v1/fleet/nodes": { json: { nodes: [node] } },
      [`GET /v1/fleet/nodes/${encodeURIComponent(hostileId)}`]: { json: node },
      "GET /v1/fleet-events/stream": streamGone,
    });
    const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime });
    renderApp(`/fleet/machines/${encodeURIComponent(hostileId)}`);
    await screen.findByRole("heading", { level: 1 });
    const shown = "opskit fleet nodes <machine-id>";
    expect(screen.getByText(shown)).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: `Copy command: ${shown}` }));
    expect(await navigator.clipboard.readText()).toBe(shown);
    for (const code of document.querySelectorAll("code.terminal__code")) {
      expect(code.textContent).not.toMatch(/rm -rf|\$\(|`|"/);
    }
  });

  it("an unknown machine (404) says so and links back to Fleet", async () => {
    mockNetwork({
      "GET /v1/meta": { json: FULL_META },
      "GET /v1/fleet/nodes": { json: { nodes: exampleFleet() } },
      "GET /v1/fleet/nodes/nobody": { status: 404, json: { error: "not found", hint: "" } },
      "GET /v1/fleet-events/stream": streamGone,
    });
    renderApp("/fleet/machines/nobody");
    expect(await screen.findByRole("heading", { name: "Unknown machine" })).toBeInTheDocument();
    expect(screen.getByText("No machine with this id has reported. It may never have been paired.")).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Back to Fleet" })).toHaveAttribute("href", "/fleet");
  });

  it("a deep link with a dotted id round-trips", async () => {
    const node = makeNode("a", { label: "alpha" });
    node.machine_id = "host.example.01";
    machine(node, [node]);
    renderApp("/fleet/machines/host.example.01");
    expect(await screen.findByRole("heading", { level: 1, name: "alpha" })).toBeInTheDocument();
  });

  it("when the comparison list fails, the machine still shows with a section error", async () => {
    const node = ws();
    const net = machine(node);
    net.set("GET /v1/fleet/nodes", { networkError: true });
    renderApp(`/fleet/machines/${encodeURIComponent(node.machine_id)}`);
    expect(await screen.findByRole("heading", { level: 1, name: "Build host" })).toBeInTheDocument();
    expect(await screen.findByRole("alert")).toHaveTextContent("Could not load the other machines (needed for comparisons) (GET /v1/fleet/nodes → network error)");
  });
});

describe("Repos matrix", () => {
  it("says 'not enrolled' only for fresh machines and 'unknown' for stale or unreported ones", async () => {
    const fresh = makeNode("a", { label: "alpha", repos: [{ slug: "r1", projection: "full", exists: true }] });
    const fresh2 = makeNode("b", { label: "beta", repos: [{ slug: "r2", exists: false }] });
    const stale = makeNode("c", { label: "gamma", receivedAgoMs: hours(9), repos: [] });
    const none = makeNode("d", { label: "delta", receivedAgoMs: null });
    board([fresh, fresh2, stale, none]);
    renderApp("/fleet/repos");
    const t = await screen.findByRole("table", { name: "Repos by machine" });
    const r1 = within(t).getByRole("row", { name: /r1/ });
    const cells = within(r1).getAllByRole("cell");
    expect(cells[0]).toHaveTextContent("Enrolled · full");
    expect(cells[1]).toHaveTextContent("not enrolled");
    expect(cells[2]).toHaveTextContent("unknown (machine stale)");
    expect(cells[3]).toHaveTextContent("unknown (not reported)");
    expect(within(t).getByRole("row", { name: /r2/ })).toHaveTextContent("Enrolled path missing");
  });
});

it("the fixtures all carry the marker (so the bundle check can prove none shipped)", () => {
  for (const n of exampleFleet()) expect(n.machine_id).toContain(FIXTURE_MARKER);
  expect(minutes(1)).toBe(60_000);
});
