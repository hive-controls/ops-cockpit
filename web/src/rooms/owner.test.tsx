import { act, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { LiveRegionProvider } from "../components/LiveRegion";
import { ApiError, NetworkError } from "../api/http";
import { CONFIRM_WINDOW_MS, TwoStepButton, failureWords } from "./owner";

beforeEach(() => vi.useFakeTimers());
afterEach(() => vi.useRealTimers());

describe("Remove → Confirm remove (D-j)", () => {
  it("arms on the first press, disarms after five seconds and does nothing unconfirmed", () => {
    const onConfirm = vi.fn();
    render(
      <LiveRegionProvider>
        <TwoStepButton label="Remove" confirmLabel="Confirm remove" describe="Remove @x" pending={false} onConfirm={onConfirm} />
      </LiveRegionProvider>,
    );
    const b = screen.getByRole("button");
    fireEvent.click(b);
    expect(b).toHaveTextContent("Confirm remove");
    act(() => void vi.advanceTimersByTime(CONFIRM_WINDOW_MS - 1));
    expect(b).toHaveTextContent("Confirm remove");
    act(() => void vi.advanceTimersByTime(2));
    expect(b).toHaveTextContent("Remove");
    expect(b).not.toHaveTextContent("Confirm");
    expect(onConfirm).not.toHaveBeenCalled();
    fireEvent.click(b);
    fireEvent.click(b);
    expect(onConfirm).toHaveBeenCalledTimes(1);
    expect(b).toHaveTextContent("Remove");
  });
});

describe("what a refusal says", () => {
  it("names each status in words and never invents a cause", () => {
    expect(failureWords(new ApiError(409, "POST /x", { error: "closed" })).title).toBe("This room changed. Review and try again.");
    expect(failureWords(new ApiError(403, "POST /x")).title).toBe("Your session cannot change rooms.");
    expect(failureWords(new ApiError(404, "POST /x")).title).toMatch(/no longer exists/);
    expect(failureWords(new ApiError(413, "POST /x")).title).toMatch(/too long/);
    expect(failureWords(new ApiError(503, "POST /x", undefined, 7)).detail).toBe("Try again in 7 s.");
    expect(failureWords(new ApiError(400, "POST /x", { error: "name is required" }))).toEqual({ title: "The server refused (400). Nothing was changed.", detail: "name is required" });
    expect(failureWords(new NetworkError("POST /x")).detail).toMatch(/may not have happened/);
  });
});
