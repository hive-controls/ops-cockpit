import { useQuery } from "@tanstack/react-query";
import type { FleetMemoryHit, FleetMemorySearchResponse, MemoryEntry } from "../generated/cockpitapi";
import { QueryRepo, QuerySearch, QueryLimit } from "../generated/cockpitapi";
import { request } from "./http";

/** What a search asks the server: the words, an optional exact repo, and how many hits. */
export interface MemoryQuery {
  q: string;
  repo: string;
  limit: number;
}

export const memorySearchKey = (p: MemoryQuery) => ["memory", "search", p.q, p.repo, p.limit] as const;
export const memoryEntryKey = (id: string) => ["memory", "entry", id] as const;

/** Runs one search. Only called with a non-blank q: an empty query is never sent. */
export function useMemorySearch(p: MemoryQuery, enabled: boolean) {
  return useQuery({
    queryKey: memorySearchKey(p),
    enabled,
    queryFn: async ({ signal }): Promise<FleetMemoryHit[]> => {
      const query: Record<string, string> = { [QuerySearch]: p.q, [QueryLimit]: String(p.limit) };
      if (p.repo) query[QueryRepo] = p.repo;
      const r = await request<FleetMemorySearchResponse>("memory.search", { query, signal });
      return r.results ?? [];
    },
  });
}

export function useMemoryEntry(id: string | undefined, enabled = true) {
  return useQuery({
    queryKey: memoryEntryKey(id ?? ""),
    enabled: enabled && !!id,
    queryFn: ({ signal }) => request<MemoryEntry>("memory.get", { params: { id: id ?? "" }, signal }),
  });
}
