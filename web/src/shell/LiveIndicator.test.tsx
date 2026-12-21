import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import type { LiveSnapshot } from "../live/liveStream";
import { LiveIndicator, SHORT_WORDS, shortWord } from "./LiveIndicator";

// The chip reads the stream's state from LiveProvider; here each test sets it, and may set the word stateWord gives.
let snapshot: LiveSnapshot;
let word: string | undefined;
vi.mock("../live/LiveProvider", async (actual) => {
  const real = await actual<typeof import("../live/LiveProvider")>();
  return { ...real, useLive: () => ({ snapshot }), stateWord: (s: LiveSnapshot) => word ?? real.stateWord(s) };
});
vi.mock("../api/authGate", async (actual) => ({ ...(await actual<typeof import("../api/authGate")>()), useSessionExpired: () => false }));

const at = (state: LiveSnapshot["state"]): LiveSnapshot => ({ state, cause: undefined, lastWakeAt: undefined, lastEventAt: undefined, refreshEverySec: 30 });
const chip = () => {
  const { container, unmount } = render(
    <QueryClientProvider client={new QueryClient()}>
      <LiveIndicator />
    </QueryClientProvider>,
  );
  const shown = [...container.querySelectorAll(".live-word__now")].map((e) => e.textContent);
  const spares = [...container.querySelectorAll(".live-word__spare")].map((e) => e.textContent);
  unmount();
  return { shown, spares };
};

describe("the live chip's word", () => {
  it("is shortWord's for every state, once, with the other words as spares, and the list's word for that state is the same", () => {
    word = undefined;
    for (const state of Object.keys(SHORT_WORDS) as LiveSnapshot["state"][]) {
      snapshot = at(state);
      const { shown, spares } = chip();
      expect(shown, state).toEqual([shortWord(snapshot)]);
      expect(SHORT_WORDS[state], `${state}: the reserved word is the shown one`).toBe(shortWord(snapshot));
      expect(spares.sort(), state).toEqual(Object.values(SHORT_WORDS).filter((w) => w !== shortWord(snapshot)).sort());
    }
  });

  it("still shows a word that is not in the list", () => {
    snapshot = at("connecting");
    word = "Reconnecting";
    const { shown, spares } = chip();
    word = undefined;
    expect(shown).toEqual(["Reconnecting"]);
    expect(spares.sort()).toEqual(Object.values(SHORT_WORDS).sort());
  });
});
