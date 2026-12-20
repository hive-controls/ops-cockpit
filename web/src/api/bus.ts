import { useQuery } from "@tanstack/react-query";
import { QueryCursor, QueryID, QueryIncludeRead, QueryLimit, QueryStatus, QueryToProject, type BusEnvelope, type BusListResponse } from "../generated/cockpitapi";
import { request } from "./http";

/** The inbox's filters. `project` empty means every project; `status` is one the server accepts. */
export interface BusFilters {
  project: string;
  status: string;
  includeRead: boolean;
}

/** One page is this many messages: the server's own default (internal/bus/limits.go). */
export const BUS_PAGE_SIZE = 50;

/** Every bus query key starts here, which is what a `bus` wake event invalidates (live/wake.ts). */
export const busKey = ["bus"] as const;
export const busListKey = (f: BusFilters) => ["bus", "list", f.project, f.status, f.includeRead] as const;
export const busMessageKey = (id: string) => ["bus", "message", id] as const;

function listQuery(f: BusFilters, cursor?: string): Record<string, string> {
  const q: Record<string, string> = { [QueryStatus]: f.status, [QueryLimit]: String(BUS_PAGE_SIZE) };
  if (f.project) q[QueryToProject] = f.project;
  if (f.includeRead) q[QueryIncludeRead] = "true";
  if (cursor) q[QueryCursor] = cursor;
  return q;
}

export interface BusPage {
  messages: BusEnvelope[];
  /** Present when older messages remain: send it back as `cursor` for the next page. */
  nextCursor: string | undefined;
}

function toPage(r: BusListResponse): BusPage {
  return { messages: r.messages ?? [], nextCursor: r.next_cursor || undefined };
}

/** One page of the inbox, newest first. `cursor` is the server's opaque next_cursor; there is no offset. */
export async function fetchBusPage(f: BusFilters, cursor?: string, signal?: AbortSignal): Promise<BusPage> {
  return toPage(await request<BusListResponse>("bus.list", { query: listQuery(f, cursor), signal }));
}

/** The newest page for a filter set. Older pages are fetched on request only (useBusInbox). */
export function useBusFirstPage(f: BusFilters, enabled = true) {
  return useQuery({ queryKey: busListKey(f), enabled, queryFn: ({ signal }) => fetchBusPage(f, undefined, signal) });
}

/** One message by id; `null` when the server answers an empty list (not found, or purged). */
export function useBusMessage(id: string | undefined) {
  return useQuery({
    queryKey: busMessageKey(id ?? ""),
    enabled: !!id,
    queryFn: async ({ signal }): Promise<BusEnvelope | null> => {
      // include_read as the CLI's `bus get` sends it: a read message is still a message.
      const r = await request<BusListResponse>("bus.get", { query: { [QueryID]: id ?? "", [QueryIncludeRead]: "true" }, signal });
      return r.messages?.[0] ?? null;
    },
  });
}
