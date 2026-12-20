import { useCallback } from "react";
import { useLocation, useSearch } from "wouter";
import { DEFAULT_SORT, SORT_KEYS, type SortDir, type SortKey } from "./model";

/** Sort state lives in the URL (?sort=…&dir=…): refresh and share keep it. */
export function useSortParams(): { key: SortKey; dir: SortDir; set: (key: SortKey) => void } {
  const search = useSearch();
  const [location, navigate] = useLocation();
  const p = new URLSearchParams(search);
  const rawKey = p.get("sort");
  const key = (SORT_KEYS as readonly string[]).includes(rawKey ?? "") ? (rawKey as SortKey) : DEFAULT_SORT.key;
  const dir: SortDir = p.get("dir") === "desc" ? "desc" : p.get("dir") === "asc" ? "asc" : DEFAULT_SORT.dir;
  const set = useCallback(
    (next: SortKey) => {
      const nextDir: SortDir = next === key ? (dir === "asc" ? "desc" : "asc") : "asc";
      const q = new URLSearchParams();
      q.set("sort", next);
      q.set("dir", nextDir);
      navigate(`${location}?${q.toString()}`, { replace: true });
    },
    [key, dir, location, navigate],
  );
  return { key, dir, set };
}
