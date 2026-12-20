// Stale or unverifiable data must never look current (UI spec 1.3: H1, H3) and
// the browser clock is not trusted.
import { screen, within } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { FakeEventSource, mockNetwork } from "../../tests/network";
import { ago, check, doctor, FULL_META, hours, makeNode, minutes, NOW } from "../../tests/fixtures";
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
});

const dateHeader = { Date: new Date(NOW).toUTCString() };
function serve(nodes: Node[], headers: Record<string, string> = dateHeader) {
  const detail = Object.fromEntries(nodes.map((n) => [`GET /v1/fleet/nodes/${encodeURIComponent(n.machine_id)}`, { json: n, headers }]));
  return mockNetwork({
    "GET /v1/meta": { json: FULL_META, headers },
    "GET /v1/fleet/nodes": { json: { nodes }, headers },
    "GET /v1/fleet-events/stream": { status: 404 },
    ...detail,
  });
}

const passing = [check("kit.version", "pass", "live"), check("hooks.git", "pass", "armed"), check("daemon", "warn", "present-inert"), check("x", "fail", "absent"), check("y", "skip", "absent")];
const withUpdate = { checked_at: ago(hours(3)), update_available: false };
const staleNode = () => makeNode("stale", { label: "stale-one", receivedAgoMs: hours(5), doctor: doctor(passing, hours(5)), update: withUpdate });
const staleAvail = () => makeNode("stale-up", { label: "stale-two", receivedAgoMs: hours(7), doctor: doctor(passing, hours(7)), update: { checked_at: ago(hours(8)), update_available: true, latest_version: "0.9.0" } });

const TRUSTED_TONES = /\bchip--(live|armed|inert|absent|danger|accent)\b/;
function successToneChips(root: HTMLElement): string[] {
  return [...root.querySelectorAll<HTMLElement>(".chip")].filter((c) => TRUSTED_TONES.test(c.className)).map((c) => `${c.className}: ${c.textContent}`);
}

describe("nothing derived from a stale inventory renders in a state tone", () => {
  it("walks the board (table and cards) and every machine page for stale nodes", async () => {
    const nodes = [staleNode(), staleAvail()];
    serve(nodes);
    const { unmount } = renderApp("/fleet");
    const table = await screen.findByRole("table", { name: /Machines/ });
    expect(table.textContent).toMatch(/Current/); // it still says what the machine last reported
    expect(table.textContent).toMatch(/as last reported/);
    expect(successToneChips(table)).toEqual([]);
    expect(successToneChips(screen.getByRole("list", { name: "Machines" }))).toEqual([]);
    expect(table.textContent).not.toMatch(/Healthy/);
    unmount();

    for (const n of nodes) {
      const { unmount: u } = renderApp(`/fleet/machines/${encodeURIComponent(n.machine_id)}`);
      await screen.findByRole("table", { name: "Checks reported by this machine" });
      const main = screen.getByRole("main");
      expect(main.textContent).toMatch(/as last reported/);
      expect(successToneChips(main)).toEqual([]); // status, mechanism, counts, update, overview: all of it
      expect(main.textContent).toMatch(/STALE/);
      u();
    }
  });

  it("a fresh node, by contrast, does show state tones (the check is not vacuous)", async () => {
    const fresh = makeNode("fresh", { label: "fresh-one", doctor: doctor(passing), update: withUpdate });
    serve([fresh]);
    renderApp(`/fleet/machines/${encodeURIComponent(fresh.machine_id)}`);
    await screen.findByRole("table", { name: "Checks reported by this machine" });
    expect(successToneChips(screen.getByRole("main")).length).toBeGreaterThan(3);
  });
});

describe("ages are computed against the server's clock, not the browser's", () => {
  it("with the browser 3 h behind, a node received 2.5 h ago is STALE (not 'Healthy · 0 sec')", async () => {
    const node = makeNode("a", { label: "alpha", receivedAgoMs: hours(2) + minutes(30), doctor: doctor([check("x", "pass", "live")], hours(2)) });
    serve([node]);
    vi.setSystemTime(NOW - hours(3)); // the browser clock
    renderApp("/fleet");
    const t = await screen.findByRole("table", { name: /Machines/ });
    const row = within(t).getAllByRole("row")[1]!;
    expect(row).toHaveTextContent(/STALE — data 2\s?hr old/);
    expect(row).not.toHaveTextContent("Healthy");
    expect(row).not.toHaveTextContent(/0\s?sec/);
  });

  it("without a Date header the browser clock is all there is (documents what the offset fixes)", async () => {
    const node = makeNode("a", { label: "alpha", receivedAgoMs: hours(2) + minutes(30), doctor: doctor([check("x", "pass", "live")], hours(2)) });
    serve([node], {});
    vi.setSystemTime(NOW - hours(3));
    renderApp("/fleet");
    const t = await screen.findByRole("table", { name: /Machines/ });
    expect(within(t).getAllByRole("row")[1]).not.toHaveTextContent(/STALE/); // wrong, and exactly what the offset prevents
  });

  it("a server timestamp in the future says so: the data is neither fresh nor Healthy", async () => {
    const node = makeNode("a", { label: "alpha", receivedAgoMs: -minutes(30), doctor: doctor([check("x", "pass", "live")]) });
    serve([node]);
    renderApp("/fleet");
    const t = await screen.findByRole("table", { name: /Machines/ });
    const row = within(t).getAllByRole("row")[1]!;
    expect(row).toHaveTextContent("Not reported");
    expect(row).toHaveTextContent("timestamped in the future");
    expect(row).toHaveTextContent("in the future (clock skew?)"); // Data age, instead of 0
    expect(row).not.toHaveTextContent("Healthy");
    expect(successToneChips(row)).toEqual([]);
  });
});

describe("doctor age is shown where it differs from data age", () => {
  it("shows 'Doctor ran … ago' only when its age differs from the inventory's by more than a minute", async () => {
    const differs = makeNode("d", { label: "differs", receivedAgoMs: minutes(5), doctor: doctor([check("x", "pass", "live")], hours(3)) });
    const same = makeNode("s", { label: "same", receivedAgoMs: minutes(5), doctor: doctor([check("x", "pass", "live")], minutes(5) + 20_000) });
    serve([differs, same]);
    renderApp("/fleet");
    const t = await screen.findByRole("table", { name: /Machines/ });
    const byName = (n: string) => within(t).getAllByRole("row").find((r) => within(r).queryByRole("link", { name: n }))!;
    expect(byName("differs")).toHaveTextContent(/Doctor ran 3\s?hr ago/);
    expect(byName("same")).not.toHaveTextContent(/Doctor ran/);
  });
});

describe("reporter strings shown as 'Unrecognised: {value}'", () => {
  it("strip format and bidi characters and truncate", async () => {
    const n = makeNode("a", { label: "alpha", doctor: doctor([check("x", "bad\u202Estatus\u200B" + "z".repeat(100), "weird\u202Emech")]) });
    serve([n]);
    renderApp(`/fleet/machines/${encodeURIComponent(n.machine_id)}`);
    const checks = await screen.findByRole("table", { name: "Checks reported by this machine" });
    expect(checks.textContent).toMatch(/Unrecognised: badstatus/);
    expect(checks.textContent).toMatch(/Unrecognised: weirdmech/);
    expect(checks.textContent).not.toMatch(/[\u202E\u200B]/);
    expect(checks.textContent).not.toContain("z".repeat(60));
  });

  it("duplicate reporter-supplied ids do not collide as React keys", async () => {
    const errors: unknown[][] = [];
    vi.spyOn(console, "error").mockImplementation((...a) => void errors.push(a));
    const n = makeNode("a", {
      label: "alpha",
      doctor: doctor([check("dup", "pass", "live"), check("dup", "warn", "armed")]),
      repos: [{ slug: "r", exists: true }, { slug: "r", exists: true }],
      overlays: [{ name: "o", enabled: true, exists: true }, { name: "o", enabled: true, exists: true }],
    });
    serve([n]);
    renderApp(`/fleet/machines/${encodeURIComponent(n.machine_id)}`);
    const checks = await screen.findByRole("table", { name: "Checks reported by this machine" });
    expect(within(checks).getAllByText("dup")).toHaveLength(2);
    expect(errors.filter((e) => String(e[0]).includes("same key"))).toEqual([]);
  });
});
