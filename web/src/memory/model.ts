// The Memory view's data rules (UI spec section 5): what the URL holds, how a
// hit becomes a title and a snippet, and the commands shown beside the view.
// Pure functions; the view only renders what they return.
import type { FleetMemoryHit } from "../generated/cockpitapi";
import { bodyText, clip, commandArg } from "../lib/text";
import type { MemoryQuery } from "../api/memory";

/** Result counts the user can pick (spec: 10/25/50, maximum 50). */
export const LIMITS = [10, 25, 50] as const;
export const DEFAULT_LIMIT = 10;
/** The server refuses a longer query (internal/memory: maxQueryBytes). */
export const MAX_QUERY_CHARS = 2048;
/** Search fields: what the repo filter may hold (cockpitapi.MemoryMaxRepoBytes is 256). */
export const MAX_REPO_CHARS = 256;

export function parseLimit(raw: string | null | undefined): number {
  const n = Number(raw);
  return (LIMITS as readonly number[]).includes(n) ? n : DEFAULT_LIMIT;
}

/** Reads ?q&repo&limit. A blank q is no search at all. */
export function parseMemoryParams(search: string): MemoryQuery {
  const p = new URLSearchParams(search);
  return { q: (p.get("q") ?? "").trim(), repo: (p.get("repo") ?? "").trim(), limit: parseLimit(p.get("limit")) };
}

/** The query string for a search, leaving out what is at its default. */
export function memorySearchString(p: MemoryQuery): string {
  const s = new URLSearchParams();
  if (p.q) s.set("q", p.q);
  if (p.repo) s.set("repo", p.repo);
  if (p.limit !== DEFAULT_LIMIT) s.set("limit", String(p.limit));
  const t = s.toString();
  return t ? `?${t}` : "";
}

export const memoryListHref = (p: MemoryQuery): string => `/memory${memorySearchString(p)}`;
export const memoryEntryHref = (id: string, p: MemoryQuery): string => `/memory/${encodeURIComponent(id)}${memorySearchString(p)}`;

/** True when a search can run: there is a non-blank query. */
export const canSearch = (p: MemoryQuery): boolean => p.q !== "";

/** The hit's title: its title, else the first line of its summary, narrative or body, else its id. */
export function titleOf(h: Pick<FleetMemoryHit, "id" | "title" | "summary" | "narrative" | "body">): string {
  for (const c of [h.title, h.summary, h.narrative, h.body]) {
    const t = clip(c ?? "", 160);
    if (t) return t;
  }
  return h.id;
}

/**
 * The hit's snippet: its summary, else its narrative, else its body, skipping
 * a field that only repeats the title (the server derives the title from the
 * summary), clipped to one short paragraph. Text only.
 */
export function snippetOf(h: Pick<FleetMemoryHit, "title" | "summary" | "narrative" | "body">): string {
  const title = clip(h.title ?? "", 400);
  for (const c of [h.summary, h.narrative, h.body]) {
    const t = clip(c ?? "", 400);
    if (t && t !== title) return clip(t, 220);
  }
  return "";
}

/** The kind to show: `kind`, else `action` (the shipped client sends the same word as both). */
export const kindOf = (h: Pick<FleetMemoryHit, "kind" | "action">): string => (h.kind || h.action || "").trim();

/** The machine as shown: its label, else its id. */
export const machineOf = (h: Pick<FleetMemoryHit, "machine_label" | "machine_id">): string => (h.machine_label || h.machine_id || "").trim();

/** "10 keyword results for “q”, ordered by keyword rank". */
export function resultsLine(count: number, q: string): string {
  return `${count} keyword ${count === 1 ? "result" : "results"} for “${bodyText(q).replace(/\s+/g, " ")}”, ordered by keyword rank`;
}

/** "Showing the top N" footer: only when the count reached the limit, so more may exist. */
export const mayHaveMore = (count: number, limit: number): boolean => count >= limit;

/** `opskit memory search "<query>" --fleet [--project <repo>] [--limit n]`, every dynamic value under the TerminalCommand rule. */
export function searchCommand(p: Pick<MemoryQuery, "q" | "repo" | "limit">): string {
  const q = p.q && /^[A-Za-z0-9._:/-]{1,128}$/.test(p.q) ? p.q : "<query>";
  let c = `opskit memory search "${q}" --fleet`;
  if (p.repo) c += ` --project ${commandArg(p.repo, "<repo>")}`;
  if (p.limit !== DEFAULT_LIMIT) c += ` --limit ${p.limit}`;
  return c;
}

/** `opskit memory show <id> --fleet`. */
export const showCommand = (id: string): string => `opskit memory show ${commandArg(id, "<id>")} --fleet`;

/** The absolute address of an entry, for Copy link. */
export const entryLink = (id: string, origin: string): string => `${origin}/memory/${encodeURIComponent(id)}`;
