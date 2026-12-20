import { useCallback, useState } from "react";
import { fetchBusPage, useBusFirstPage, type BusFilters, type BusPage } from "../api/bus";
import type { BusEnvelope } from "../generated/cockpitapi";

interface Older {
  /** The filters and the first page this older data belongs to: another stamp means it is stale. */
  stamp: string;
  pages: BusPage[];
  loading: boolean;
  error: unknown;
}

export interface Inbox {
  /** The newest page, as a query (loading, error, refetching). */
  first: ReturnType<typeof useBusFirstPage>;
  /** Everything loaded, newest first: the first page, then the older pages asked for. */
  messages: BusEnvelope[];
  /** The ids of the messages the newest page holds (older pages never carry a "New" marker). */
  firstIds: string[];
  /** The cursor of the next older page, when older messages remain. */
  nextCursor: string | undefined;
  loadingOlder: boolean;
  olderError: unknown;
  /** How many messages the last Load older added, and the id of the first of them. */
  loadOlder: () => Promise<{ added: number; firstId: string | undefined } | null>;
}

/**
 * The inbox: one query for the newest page, and older pages fetched ONLY when
 * asked for, one at a time, with the server's cursor (never an offset, never
 * all pages up front). A refetch of the newest page (a bus wake, focus, Retry)
 * discards the older pages, so Load older is offered again and nothing shows
 * a mix of two moments (UI spec section 6).
 */
export function useBusInbox(filters: BusFilters, enabled = true): Inbox {
  const first = useBusFirstPage(filters, enabled);
  const stamp = `${filters.project}\u0000${filters.status}\u0000${filters.includeRead}\u0000${first.dataUpdatedAt}`;
  const [older, setOlder] = useState<Older>({ stamp: "", pages: [], loading: false, error: undefined });
  const mine = older.stamp === stamp;
  const pages = mine ? older.pages : [];
  const nextCursor = (pages.length > 0 ? pages[pages.length - 1] : first.data)?.nextCursor;

  const loadOlder = useCallback(async () => {
    if (!nextCursor) return null;
    setOlder((o) => ({ stamp, pages: o.stamp === stamp ? o.pages : [], loading: true, error: undefined }));
    try {
      const page = await fetchBusPage(filters, nextCursor);
      setOlder((o) => (o.stamp === stamp ? { ...o, pages: [...o.pages, page], loading: false } : o));
      return { added: page.messages.length, firstId: page.messages[0]?.id };
    } catch (e) {
      setOlder((o) => (o.stamp === stamp ? { ...o, loading: false, error: e } : o));
      return null;
    }
  }, [filters, nextCursor, stamp]);

  return {
    first,
    messages: [...(first.data?.messages ?? []), ...pages.flatMap((p) => p.messages)],
    firstIds: (first.data?.messages ?? []).map((m) => m.id),
    nextCursor,
    loadingOlder: mine && older.loading,
    olderError: mine ? older.error : undefined,
    loadOlder,
  };
}
