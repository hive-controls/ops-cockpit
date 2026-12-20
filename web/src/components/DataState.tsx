import type { ReactNode } from "react";
import type { UseQueryResult } from "@tanstack/react-query";
import { ApiError } from "../api/http";
import { ErrorState, ForbiddenState, LoadingState, RateLimitedState, RefreshingMark, UnauthenticatedState } from "./states";

interface Props<T> {
  query: Pick<UseQueryResult<T>, "status" | "data" | "error" | "isFetching" | "dataUpdatedAt" | "refetch">;
  /** The thing, as it reads in "Could not load {what}" ("machines"). */
  what: string;
  /** What a 403 would stop the user doing ("read machines"). */
  verb?: string;
  /** True when the (complete, unfiltered) list has nothing in it. */
  isEmpty?: (data: T) => boolean;
  /** Rendered instead of children when isEmpty (build it with EmptyState). */
  empty?: ReactNode;
  children: (data: T, ctx: { refreshing: boolean }) => ReactNode;
}

/**
 * The one wrapper that guarantees UI spec 1.4 for a query: loading, error
 * (naming the request and the last-good time), forbidden, rate-limited,
 * unauthenticated and empty. Previous data stays visible during a refetch and
 * after a failed refetch, marked as such (the "partial" and "stale" rules).
 */
export function DataState<T>({ query, what, verb, isEmpty, empty, children }: Props<T>) {
  const { status, data, error, isFetching, dataUpdatedAt, refetch } = query;
  const retry = () => void refetch();
  const hasData = data !== undefined;

  if (!hasData) {
    if (status === "pending" || (status === "error" && !error)) return <LoadingState what={what} onRetry={retry} />;
    if (error instanceof ApiError) {
      if (error.status === 401) return <UnauthenticatedState />;
      if (error.status === 403) return <ForbiddenState verb={verb ?? `read ${what}`} />;
      if (error.status === 429) return <RateLimitedState key={error.retryAfterSec ?? 0} retryAfterSec={error.retryAfterSec} onRetry={retry} />;
      // A busy server that says when to come back (503 with Retry-After) is told the same way: the wait is shown and Retry is held until it ends.
      if (error.status === 503 && error.retryAfterSec) {
        return <RateLimitedState key={error.retryAfterSec} title="The server is busy." retryAfterSec={error.retryAfterSec} onRetry={retry} />;
      }
    }
    return <ErrorState what={what} error={error} lastLoadedAt={dataUpdatedAt || undefined} onRetry={retry} />;
  }

  const failed = status === "error";
  if (isEmpty?.(data) && empty !== undefined && !failed) {
    return (
      <div aria-busy={isFetching}>
        {isFetching ? <RefreshingMark /> : null}
        {empty}
      </div>
    );
  }
  return (
    <div aria-busy={isFetching}>
      {failed ? <ErrorState inline what={what} error={error} lastLoadedAt={dataUpdatedAt || undefined} onRetry={retry} /> : null}
      {isFetching && !failed ? <RefreshingMark /> : null}
      {children(data, { refreshing: isFetching })}
    </div>
  );
}
