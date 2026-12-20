// The dialog returns focus to the control that opened it, also when a click did not focus that control (Safari).
import { fireEvent, render, screen } from "@testing-library/react";
import { useState } from "react";
import { describe, expect, it } from "vitest";
import { Dialog } from "./Dialog";

function Opener() {
  const [open, setOpen] = useState(false);
  return (
    <>
      <button type="button" onClick={() => setOpen(true)}>
        Close room…
      </button>
      {open ? (
        <Dialog title="Close it?" onClose={() => setOpen(false)}>
          <p>Sure?</p>
        </Dialog>
      ) : null}
    </>
  );
}

describe("Dialog", () => {
  it("returns focus to the button that opened it when the click left focus on the page, as Safari does", () => {
    render(<Opener />);
    const button = screen.getByRole("button", { name: "Close room…" });
    // Safari: the pointer presses and clicks the button, and focus stays where it was.
    fireEvent.pointerDown(button);
    fireEvent.click(button);
    expect(document.activeElement).not.toBe(button);
    fireEvent.keyDown(screen.getByRole("dialog"), { code: "Escape" });
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(document.activeElement).toBe(button);
  });
});
