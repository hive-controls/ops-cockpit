import { useQuery } from "@tanstack/react-query";
import { type Meta } from "../generated/cockpitapi";
import { ApiError, request } from "./http";

export const metaKey = ["meta"] as const;

/** The full form (signed in) always carries server_version; the short form never does. */
export function isFullMeta(m: Meta | undefined): m is Meta & { server_version: string } {
  return !!m && typeof m.server_version === "string" && m.server_version !== "";
}

export function fetchMeta(signal?: AbortSignal): Promise<Meta> {
  return request<Meta>("meta.get", { signal });
}

export type BootView = "loading" | "failed" | "sign-in" | "shell";

/**
 * What the app shows for the state of the meta query (UI spec 1.4). The
 * "cannot determine what this server offers" page is for boot only: once any
 * meta was read, a failed refetch keeps the shell, its last data and the
 * paused or offline state, and the live client's slow timer keeps asking.
 */
export function bootView(q: { status: "pending" | "error" | "success"; data: Meta | undefined }): BootView {
  if (q.data === undefined) return q.status === "error" ? "failed" : "loading";
  return isFullMeta(q.data) ? "shell" : "sign-in";
}

export function useMeta() {
  return useQuery({
    queryKey: metaKey,
    queryFn: ({ signal }) =>
      fetchMeta(signal).catch((e: unknown) => {
        // An invalid explicit credential answers 401: that is "not signed in".
        if (e instanceof ApiError && e.status === 401) return { contract_version: "", mode: "" } as Meta;
        throw e;
      }),
  });
}

/** True when the server advertises the capability (only the full meta lists any). */
export function hasCapability(meta: Meta | undefined, cap: string): boolean {
  return isFullMeta(meta) && (meta.capabilities ?? []).includes(cap);
}

