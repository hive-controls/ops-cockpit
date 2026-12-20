import { act, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { ApiError, NetworkError } from "../api/http";
import { Chip, EvidenceChip, MechanismState } from "./Chip";
import { MECHANISMS } from "../fleet/model";
import { DataState } from "./DataState";
import { OperatorText } from "./OperatorText";
import { TerminalCommand } from "./TerminalCommand";
import { LiveRegionProvider } from "./LiveRegion";
import { StatusBanner } from "./StatusBanner";
import { EmptyState, ErrorState, ForbiddenState, LoadingState, NotOfferedState, RateLimitedState, UnauthenticatedState } from "./states";
import {  } from "../generated/cockpitapi";

beforeEach(() => vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout", "setInterval", "clearInterval", "Date"] }));
afterEach(() => vi.useRealTimers());

type Q = Parameters<typeof DataState<string[]>>[0]["query"];
const q = (o: Partial<Q>): Q => ({ status: "pending", data: undefined, error: null, isFetching: false, dataUpdatedAt: 0, refetch: vi.fn() as never, ...o }) as Q;

describe("Loading (spec 1.4)", () => {
  it("shows a skeleton only after 150 ms, with aria-busy", () => {
    render(<LoadingState what="machines" />);
    const status = screen.getByRole("status");
    expect(status).toHaveAttribute("aria-busy", "true");
    expect(screen.getByText("Loading machines")).toBeInTheDocument();
    expect(status.querySelector(".skeleton")).toBeNull();
    act(() => void vi.advanceTimersByTime(150));
    expect(status.querySelector(".skeleton")).not.toBeNull();
  });
  it("after 10 s says Still loading and offers Retry", () => {
    const retry = vi.fn();
    render(<LoadingState what="machines" onRetry={retry} />);
    expect(screen.queryByText(/Still loading/)).toBeNull();
    act(() => void vi.advanceTimersByTime(10_000));
    expect(screen.getByText(/Still loading machines/)).toBeInTheDocument();
    screen.getByRole("button", { name: "Retry" }).click();
    expect(retry).toHaveBeenCalled();
  });
});

describe("Error (H7, X-8)", () => {
  it("names the thing, the request, the status and the last-good time; shows the server's message and hint verbatim", () => {
    const err = new ApiError(502, "GET /v1/fleet/nodes", { error: "upstream unavailable", hint: "retry in a minute" });
    render(<ErrorState what="machines" error={err} lastLoadedAt={Date.parse("2026-12-14T12:03:00Z")} onRetry={() => {}} />);
    const alert = screen.getByRole("alert");
    expect(alert).toHaveTextContent("Could not load machines (GET /v1/fleet/nodes → 502). Last loaded");
    expect(screen.getByText("upstream unavailable")).toBeInTheDocument();
    expect(screen.getByText("retry in a minute")).toBeInTheDocument();
    expect(screen.getByText("Details")).toBeInTheDocument();
  });
  it("a network failure is named as such", () => {
    render(<ErrorState what="machines" error={new NetworkError("GET /v1/fleet/nodes")} lastLoadedAt={undefined} onRetry={() => {}} />);
    expect(screen.getByRole("alert")).toHaveTextContent("GET /v1/fleet/nodes → network error). Nothing has loaded yet.");
  });
  it("Retry calls back", async () => {
    vi.useRealTimers();
    const retry = vi.fn();
    render(<ErrorState what="x" error={new Error("boom")} lastLoadedAt={undefined} onRetry={retry} />);
    await userEvent.click(screen.getByRole("button", { name: "Retry" }));
    expect(retry).toHaveBeenCalledTimes(1);
  });
});

describe("Forbidden, rate-limited, not offered, unauthenticated, empty", () => {
  it("403 names the verb and only the missing tier", () => {
    render(<ForbiddenState verb="read machines" />);
    expect(screen.getByRole("alert")).toHaveTextContent("Your session cannot read machines.");
    expect(screen.getByRole("alert")).toHaveTextContent("read tier");
  });
  it("429 counts down Retry-After and enables Retry at zero", () => {
    render(<RateLimitedState retryAfterSec={3} onRetry={() => {}} />);
    expect(screen.getByRole("alert")).toHaveTextContent("You can try again in 3 s.");
    expect(screen.getByRole("button", { name: "Retry" })).toBeDisabled();
    act(() => void vi.advanceTimersByTime(3000));
    expect(screen.getByRole("alert")).toHaveTextContent("You can try again now.");
    expect(screen.getByRole("button", { name: "Retry" })).toBeEnabled();
  });
  it("not offered says so on the page, with a heading to focus", () => {
    render(<NotOfferedState what="Memory" />);
    expect(screen.getByRole("heading", { level: 1, name: "Memory" })).toHaveAttribute("tabindex", "-1");
    expect(screen.getByRole("status")).toHaveTextContent("Not offered by this server.");
  });
  it("unauthenticated keeps the user's place", () => {
    render(<UnauthenticatedState />);
    expect(screen.getByRole("status")).toHaveTextContent("Your place and anything you typed are kept");
  });
  it("empty first run carries its own title and commands", () => {
    render(
      <LiveRegionProvider>
        <EmptyState title="No machines have reported yet.">
          <TerminalCommand command="opskit daemon install" />
        </EmptyState>
      </LiveRegionProvider>,
    );
    expect(screen.getByText("No machines have reported yet.")).toBeInTheDocument();
    expect(screen.getByText("opskit daemon install")).toBeInTheDocument();
  });
});

describe("DataState wrapper", () => {
  it("pending → loading", () => {
    render(<DataState query={q({})} what="machines">{() => <p>data</p>}</DataState>);
    expect(screen.getByText("Loading machines")).toBeInTheDocument();
  });
  it("error without data → named error with Retry", () => {
    const refetch = vi.fn();
    render(
      <DataState query={q({ status: "error", error: new ApiError(500, "GET /v1/x", { error: "boom" }), refetch: refetch as never })} what="machines">
        {() => <p>data</p>}
      </DataState>,
    );
    expect(screen.getByRole("alert")).toHaveTextContent("Could not load machines (GET /v1/x → 500)");
    screen.getByRole("button", { name: "Retry" }).click();
    expect(refetch).toHaveBeenCalled();
  });
  it("keeps the last good data visible, with an inline error naming the last-good time (Partial / Stale)", () => {
    render(
      <DataState query={q({ status: "error", data: ["kept"], error: new NetworkError("GET /v1/x"), dataUpdatedAt: Date.parse("2026-12-14T11:00:00Z") })} what="machines">
        {(d) => <p>{d.join()}</p>}
      </DataState>,
    );
    expect(screen.getByText("kept")).toBeInTheDocument();
    expect(screen.getByRole("alert")).toHaveTextContent("Could not load machines (GET /v1/x → network error). Last loaded");
  });
  it("marks previous data as refreshing during a refetch and sets aria-busy", () => {
    const { container } = render(<DataState query={q({ status: "success", data: ["a"], isFetching: true })} what="machines">{(d) => <p>{d}</p>}</DataState>);
    expect(screen.getByText("Refreshing…")).toBeInTheDocument();
    expect(container.firstElementChild).toHaveAttribute("aria-busy", "true");
  });
  it("403, 429 and 401 map to their states", () => {
    const mk = (status: number) => q({ status: "error", error: new ApiError(status, "GET /v1/x", undefined, 5) });
    const { rerender } = render(<DataState query={mk(403)} what="machines">{() => null}</DataState>);
    expect(screen.getByRole("alert")).toHaveTextContent("Your session cannot read machines");
    rerender(<DataState query={mk(429)} what="machines">{() => null}</DataState>);
    expect(screen.getByRole("alert")).toHaveTextContent("Too many requests");
    rerender(<DataState query={mk(401)} what="machines">{() => null}</DataState>);
    expect(screen.getByRole("status")).toHaveTextContent("Signing in again");
  });
  it("empty renders the supplied first-run content, not children", () => {
    render(
      <DataState query={q({ status: "success", data: [] })} what="machines" isEmpty={(d) => d.length === 0} empty={<p>first run</p>}>
        {() => <p>rows</p>}
      </DataState>,
    );
    expect(screen.getByText("first run")).toBeInTheDocument();
    expect(screen.queryByText("rows")).toBeNull();
  });
});

describe("X-10: every state chip has a glyph and text", () => {
  it("Chip, MechanismState and EvidenceChip", () => {
    const { container } = render(
      <>
        <Chip tone="live" glyph="pass">Healthy</Chip>
        {MECHANISMS.map((m) => (
          <MechanismState key={m} state={m} />
        ))}
        <MechanismState state="something-new" />
        <EvidenceChip kind="stale" />
        <EvidenceChip kind="not-reported" />
        <EvidenceChip kind="derived" />
        <EvidenceChip kind="error" />
      </>,
    );
    const chips = container.querySelectorAll(".chip");
    expect(chips.length).toBe(1 + 4 + 1 + 4);
    for (const c of chips) {
      expect(c.querySelector("svg.glyph use")).not.toBeNull();
      expect(c.querySelector(".chip__word")?.textContent?.trim()).toBeTruthy();
    }
  });
  it("the four mechanism states differ in shape and word", () => {
    const { container } = render(
      <>
        {MECHANISMS.map((m) => (
          <MechanismState key={m} state={m} />
        ))}
      </>,
    );
    const shapes = [...container.querySelectorAll("use")].map((u) => u.getAttribute("href"));
    expect(new Set(shapes).size).toBe(4);
    expect([...container.querySelectorAll(".chip__word")].map((w) => w.textContent)).toEqual(["Absent", "Present, inert", "Armed", "Live"]);
  });
});

describe("OperatorText (X-17)", () => {
  it("renders markup inert, strips bidi/zero-width, isolates with bdi, truncates with the full value in the name", () => {
    const { container } = render(<OperatorText value={`<img src=x onerror=alert(1)>\u202E\u200B${"y".repeat(200)}`} />);
    const bdi = container.querySelector("bdi")!;
    expect(container.querySelector("img")).toBeNull();
    expect(bdi.textContent).not.toMatch(/[\u202E\u200B]/);
    expect(Array.from(bdi.textContent!)).toHaveLength(41);
    expect(bdi.getAttribute("aria-label")).toContain("<img src=x onerror=alert(1)>");
    expect(bdi.getAttribute("title")).toBe(bdi.getAttribute("aria-label"));
  });
});

describe("TerminalCommand (FB-9)", () => {
  it("copies exactly what it shows and announces Copied politely", async () => {
    vi.useRealTimers();
    const user = userEvent.setup();
    render(
      <LiveRegionProvider>
        <TerminalCommand command="opskit fleet nodes <machine-id>" />
      </LiveRegionProvider>,
    );
    await user.click(screen.getByRole("button", { name: "Copy command: opskit fleet nodes <machine-id>" }));
    expect(await navigator.clipboard.readText()).toBe("opskit fleet nodes <machine-id>");
    expect(screen.getByTestId("live-region")).toHaveTextContent("Copied");
    expect(screen.getByTestId("live-region")).toHaveAttribute("aria-live", "polite");
  });
});

describe("StatusBanner", () => {
  it("renders glyph, text and actions", () => {
    const { container } = render(<StatusBanner tone="warn" glyph="paused" actions={<button type="button">Refresh now</button>}>Live updates paused</StatusBanner>);
    expect(container.querySelector("svg.glyph")).not.toBeNull();
    expect(screen.getByText("Live updates paused")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Refresh now" })).toBeInTheDocument();
  });
});
