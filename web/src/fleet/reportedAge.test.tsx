// The Health cell says how old the machine's report is, beside the state it
// reported ("Healthy" is what the machine last said, not a claim about now).
import { act, render, screen } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { check, doctor, hours, makeNode, minutes, NOW } from "../../tests/fixtures";
import { STALE_AFTER_MS } from "./model";
import { HealthCell } from "./cells";
import { setServerOffset } from "../lib/time";

beforeEach(() => {
  vi.useFakeTimers({ toFake: ["Date", "setInterval", "clearInterval"] });
  vi.setSystemTime(NOW);
  setServerOffset(0);
});
afterEach(() => {
  setServerOffset(0);
  vi.useRealTimers();
});

const pass = [check("kit.version", "pass", "live")];
const cell = (receivedAgoMs: number | null, checks = pass) => {
  const node = makeNode("a", { label: "alpha", receivedAgoMs, doctor: receivedAgoMs === null ? null : doctor(checks, receivedAgoMs) });
  return render(<HealthCell node={node} now={NOW} />);
};

describe("the Health cell shows when the machine last reported", () => {
  it("reads 'reported 12 min ago' beside Healthy, with the exact time in <time datetime> and its title", () => {
    const { container } = cell(minutes(12));
    expect(screen.getByText("Healthy")).toBeInTheDocument();
    const t = container.querySelector("time")!;
    expect(t).toHaveTextContent("reported 12 min ago");
    expect(t.getAttribute("datetime")).toBe(new Date(NOW - minutes(12)).toISOString());
    expect(t.getAttribute("title")).toBeTruthy();
  });

  it("shows the age beside a failing state as well", () => {
    cell(minutes(3), [check("x", "fail", "absent")]);
    expect(screen.getByText(/1 fail/)).toBeInTheDocument();
    expect(screen.getByText("reported 3 min ago")).toBeInTheDocument();
  });

  it.each([
    [0, "reported just now"],
    [59_000, "reported just now"],
    [60_000, "reported 1 min ago"],
    [minutes(59), "reported 59 min ago"],
    [minutes(60), "reported 1 h ago"],
  ])("at %i ms old the text is %s", (age, text) => {
    cell(age);
    expect(screen.getByText(text)).toBeInTheDocument();
  });

  it("just under the stale threshold is still Healthy with its age; just over is STALE and the age stays in the chip", () => {
    expect(STALE_AFTER_MS).toBe(hours(2));
    const under = cell(STALE_AFTER_MS - 1000);
    expect(screen.getByText("Healthy")).toBeInTheDocument();
    expect(screen.getByText("reported 1 h ago")).toBeInTheDocument();
    under.unmount();
    const over = cell(STALE_AFTER_MS + 1000);
    expect(screen.queryByText("Healthy")).toBeNull();
    expect(screen.getByText(/STALE — data 2\s?hr old/)).toBeInTheDocument();
    expect(over.container.querySelector("time")).toBeNull(); // one age (in the chip), not two
  });

  it("a machine that never reported keeps the Not reported state and shows no age", () => {
    cell(null);
    expect(screen.getByText(/No inventory has been received/)).toBeInTheDocument();
    expect(document.querySelector("time")).toBeNull();
  });

  it("a report a little ahead of the clock reads 'just now', never 'in N min'", () => {
    cell(-minutes(1));
    expect(screen.getByText("reported just now")).toBeInTheDocument();
    expect(document.body.textContent).not.toMatch(/\bin \d/);
  });

  it("the age moves with the shared 30 s clock and is never in a live region", () => {
    const { container } = cell(minutes(12));
    expect(screen.getByText("reported 12 min ago")).toBeInTheDocument();
    for (let i = 0; i < 12; i++) act(() => void vi.advanceTimersByTime(30_000)); // 6 minutes, on the timer only
    expect(screen.getByText("reported 18 min ago")).toBeInTheDocument();
    expect(container.querySelector("time")!.closest("[aria-live], [role='status'], [role='alert']")).toBeNull();
  });
});
