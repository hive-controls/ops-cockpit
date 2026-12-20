import { createContext, useContext, useEffect, useMemo, useRef, useSyncExternalStore, type ReactNode } from "react";
import { useQueryClient } from "@tanstack/react-query";
import { ApiError, NetworkError } from "../api/http";
import { fetchMeta, isFullMeta } from "../api/meta";
import { markExpired, useSessionExpired } from "../api/authGate";
import { LiveStream, type EventSourceLike, type LiveSnapshot, type ProbeResult } from "./liveStream";
import { invalidateForWakes } from "./wake";
import { useAnnounce } from "../components/LiveRegion";

interface LiveApi {
  snapshot: LiveSnapshot;
  refreshNow(): void;
  reconnectNow(): void;
}
const Ctx = createContext<LiveApi | null>(null);

export async function probeMeta(): Promise<ProbeResult> {
  try {
    const m = await fetchMeta();
    // An expired or absent cookie is "no credential": /v1/meta answers 200 with the short form.
    return isFullMeta(m) ? "ok" : "unauthenticated";
  } catch (e) {
    if (e instanceof NetworkError) return "network";
    if (e instanceof ApiError && e.status === 401) return "unauthenticated";
    return "other";
  }
}

export type CreateEventSource = (url: string) => EventSourceLike;
const defaultCreate: CreateEventSource = (url) => new EventSource(url) as unknown as EventSourceLike;

/** Runs the wake stream for as long as the user is signed in. */
export function LiveProvider({
  streamOffered,
  children,
  createEventSource = defaultCreate,
  probe = probeMeta,
}: {
  streamOffered: boolean;
  children: ReactNode;
  createEventSource?: CreateEventSource;
  probe?: () => Promise<ProbeResult>;
}) {
  const qc = useQueryClient();
  const announce = useAnnounce();
  const expired = useSessionExpired();

  const stream = useMemo(
    () =>
      new LiveStream({
        streamOffered,
        createEventSource,
        probe,
        onWake: (wakes) => invalidateForWakes(qc, wakes),
        onRefresh: () => void qc.invalidateQueries(),
        onUnauthenticated: markExpired,
      }),
    [qc, streamOffered, createEventSource, probe],
  );

  useEffect(() => {
    stream.start();
    const onVisible = () => {
      if (document.visibilityState === "visible") void qc.invalidateQueries();
    };
    document.addEventListener("visibilitychange", onVisible);
    return () => {
      document.removeEventListener("visibilitychange", onVisible);
      stream.stop();
    };
  }, [stream, qc]);

  // After the gate re-authenticated, the stream reconnects and every query refetches once.
  const wasExpired = useRef(false);
  useEffect(() => {
    if (wasExpired.current && !expired) {
      stream.reconnectNow();
      void qc.invalidateQueries();
    }
    wasExpired.current = expired;
  }, [expired, stream, qc]);

  const snapshot = useSyncExternalStore(stream.subscribe, stream.getSnapshot);

  // The stream state belongs to a session. The cleanup of this effect runs when the provider unmounts (the
  // sign-in page replaced the shell) and when `expired` changes (the session gate opened, or the user signed
  // in again): in both the polite region must stop saying "Live". `expired` is a dependency for that reason.
  useEffect(() => () => announce(""), [expired, announce]);

  // One polite announcement per indicator state change, never per refetch.
  const prev = useRef<string | null>(null);
  useEffect(() => {
    const word = stateWord(snapshot);
    if (prev.current !== null && prev.current !== word) announce(word);
    prev.current = word;
  }, [snapshot, announce]);

  const api = useMemo<LiveApi>(
    () => ({ snapshot, refreshNow: () => stream.refreshNow(), reconnectNow: () => stream.reconnectNow() }),
    [snapshot, stream],
  );
  return <Ctx.Provider value={api}>{children}</Ctx.Provider>;
}

export function useLive(): LiveApi {
  const v = useContext(Ctx);
  if (!v) throw new Error("useLive outside LiveProvider");
  return v;
}

/** The indicator word for a snapshot. */
export function stateWord(s: LiveSnapshot): string {
  switch (s.state) {
    case "live":
      return "Live";
    case "connecting":
      return "Connecting";
    case "offline":
      return "Offline";
    case "paused":
      return `Live updates paused — refreshing every ${s.refreshEverySec} seconds`;
  }
}

/** The live snapshot, or null outside a LiveProvider (so views render in isolation). */
export function useLiveSnapshot(): LiveSnapshot | null {
  return useContext(Ctx)?.snapshot ?? null;
}
