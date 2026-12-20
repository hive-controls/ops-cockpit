// X-13: dates in the user's locale with ISO in <time datetime>; relative ages
// refresh at least every 30 s and are never announced.
import { act, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { mockNetwork } from "../tests/network";
import { exampleFleet, FULL_META, NOW } from "../tests/fixtures";
import { renderApp } from "../tests/render";
import { Time } from "./components/Time";
import { formatAge, formatDateTime } from "./lib/time";

beforeEach(() => {
  vi.useFakeTimers({ toFake: ["Date", "setInterval", "clearInterval"] });
  vi.setSystemTime(NOW);
});
afterEach(() => {
  vi.unstubAllGlobals();
  vi.useRealTimers();
});

describe("X-13", () => {
  it("every <time> on the board and the machine page carries a valid ISO datetime, and none sits in a live region", async () => {
    const nodes = exampleFleet();
    // The answers arrive after the page heading is already on screen, so the
    // test cannot pass by the luck of scheduling: it must wait for the data.
    const late = async <T,>(json: T) => {
      await new Promise((r) => setTimeout(r, 100));
      return { json };
    };
    mockNetwork({
      "GET /v1/meta": { json: FULL_META },
      "GET /v1/fleet/nodes": () => late({ nodes }),
      [`GET /v1/fleet/nodes/${encodeURIComponent(nodes[0]!.machine_id)}`]: () => late(nodes[0]),
      "GET /v1/fleet-events/stream": { status: 404 },
    });
    for (const path of ["/fleet", `/fleet/machines/${encodeURIComponent(nodes[0]!.machine_id)}`]) {
      const { unmount } = renderApp(path);
      await screen.findByRole("heading", { level: 1 });
      // Wait for the condition (data rendered), not for a span of time.
      await waitFor(() => expect(document.querySelectorAll("time").length).toBeGreaterThan(3), { timeout: 10_000 });
      const times = [...document.querySelectorAll("time")];
      for (const t of times) {
        const iso = t.getAttribute("datetime");
        expect(iso, `a <time> without datetime: ${t.textContent}`).toBeTruthy();
        expect(Number.isNaN(Date.parse(iso!))).toBe(false);
        expect(t.closest("[aria-live], [role='status'], [role='alert']"), `<time> ${iso} is inside a live region`).toBeNull();
      }
      unmount();
    }
  });

  it("a relative age refreshes with the shared clock at least every 30 s", () => {
    const iso = new Date(NOW - 10 * 60_000).toISOString();
    render(<Time iso={iso} />);
    expect(screen.getByText(/10\s?min/)).toBeInTheDocument();
    act(() => void vi.advanceTimersByTime(30_000 + 1));
    expect(screen.getByText(/10\s?min|11\s?min/)).toBeInTheDocument();
    act(() => void vi.advanceTimersByTime(30_000));
    expect(screen.getByText(/11\s?min/)).toBeInTheDocument(); // it moved on without any other trigger
  });

  it("ages and full dates are formatted by Intl in the user's locale", () => {
    expect(formatAge(5 * 3_600_000, "en")).toMatch(/5\s?hr/);
    expect(formatAge(5 * 3_600_000, "de")).toMatch(/5\s?Std/);
    expect(formatDateTime("2026-12-14T12:00:00Z", "en-US")).not.toBe(formatDateTime("2026-12-14T12:00:00Z", "de-DE"));
    expect(formatDateTime("2026-12-14T12:00:00Z")).toBe(new Intl.DateTimeFormat(undefined, { dateStyle: "medium", timeStyle: "medium" }).format(Date.parse("2026-12-14T12:00:00Z")));
  });
});
