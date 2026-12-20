import { createContext, useCallback, useContext, useMemo, useRef, useState, type ReactNode } from "react";

type Announce = (message: string) => void;
const Ctx = createContext<Announce>(() => {});

/**
 * One polite live region for the whole app. Callers announce deliberate events
 * (a copy, a live-state change); relative ages and refetches never announce.
 */
export function LiveRegionProvider({ children }: { children: ReactNode }) {
  const [text, setText] = useState("");
  const flip = useRef(false);
  const announce = useCallback<Announce>((m) => {
    // Alternate a zero-width suffix so repeating the same message still announces.
    // An empty message clears the region: nothing stays announced after its subject is gone.
    flip.current = !flip.current;
    setText(m === "" ? "" : m + (flip.current ? "" : "\u200b"));
  }, []);
  const value = useMemo(() => announce, [announce]);
  return (
    <Ctx.Provider value={value}>
      {children}
      <div className="visually-hidden" role="status" aria-live="polite" aria-atomic="true" data-testid="live-region">
        {text}
      </div>
    </Ctx.Provider>
  );
}

export function useAnnounce(): Announce {
  return useContext(Ctx);
}
