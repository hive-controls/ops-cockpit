import { describe, expect, it } from "vitest";
import { bootView } from "./meta";
import { FULL_META, SHORT_META } from "../../tests/fixtures";

// The boot state machine (UI spec 1.4): "cannot determine" is for boot only.
describe("bootView", () => {
  it("before any meta was read: loading, then the failure page", () => {
    expect(bootView({ status: "pending", data: undefined })).toBe("loading");
    expect(bootView({ status: "error", data: undefined })).toBe("failed");
  });
  it("a failed refetch keeps whatever was shown: the shell or the sign-in page", () => {
    expect(bootView({ status: "error", data: FULL_META })).toBe("shell");
    expect(bootView({ status: "success", data: FULL_META })).toBe("shell");
    expect(bootView({ status: "error", data: SHORT_META })).toBe("sign-in");
    expect(bootView({ status: "success", data: SHORT_META })).toBe("sign-in");
  });
});
