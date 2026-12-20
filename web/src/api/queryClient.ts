import { QueryClient } from "@tanstack/react-query";

/**
 * One client for the app. Errors are shown, not hidden: no automatic retries
 * (the user has Retry, wakes, focus and the paused-state timer), and requests
 * run even when the browser reports offline so the failure is real and named.
 * State-changing requests are mutations, which never retry.
 */
export function createQueryClient(): QueryClient {
  return new QueryClient({
    defaultOptions: {
      queries: { retry: false, networkMode: "always", refetchOnWindowFocus: true, staleTime: 0, gcTime: 5 * 60_000 },
      mutations: { retry: false, networkMode: "always" },
    },
  });
}
