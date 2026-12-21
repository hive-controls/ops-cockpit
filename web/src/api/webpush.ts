// Web push: the browser's own channel to this server (internal/webpush routes.go; not contract routes, like the session
// cookie). Asked only when the server lists "approvals", which web push needs; GET key answering 404 means the server
// does not send notifications. Every write here is a person route: the browser sends it with the session cookie.
import { useQuery } from "@tanstack/react-query";
import { ApiError, request } from "./http";

/** GET /v1/web-push/key: the server key to subscribe with (an uncompressed P-256 point, base64url) and its id. */
export interface WebPushKey {
  public_key: string;
  key_id: string;
}

/** A device as the server reports it. Every field is present, "" when unknown; times are RFC 3339 UTC. */
export interface PushDevice {
  id: string;
  host: string;
  key_id: string;
  created_at: string;
  state: string; // present-inert, armed or live
  last_attempt_at: string;
  last_failure: string; // "", unreachable, refused, auth, too-large or rate-limited
  last_accepted_at: string;
  last_delivered_at: string;
}

/** The body of PUT /v1/web-push/subscription. */
export interface SubscriptionBody {
  endpoint: string;
  p256dh: string;
  auth: string;
  key_id: string;
  replaces?: string;
}

export const webPushKey = ["webpush"] as const;
export const serverKeyKey = ["webpush", "key"] as const;
export const devicesKey = ["webpush", "devices"] as const;

/** The server's key, or null when the server does not send notifications (404). A key of the wrong form is an error. */
export async function fetchServerKey(signal?: AbortSignal): Promise<WebPushKey | null> {
  let k: WebPushKey;
  try {
    k = await request<WebPushKey>("webpush.key", { signal });
  } catch (e) {
    if (e instanceof ApiError && e.status === 404) return null;
    throw e;
  }
  if (!k || typeof k.public_key !== "string" || !/^[A-Za-z0-9_-]{87}$/.test(k.public_key) || typeof k.key_id !== "string" || !/^[0-9a-f]{8}$/.test(k.key_id)) {
    throw new Error("GET /v1/web-push/key answered a key that is not of the expected form");
  }
  return k;
}

export const serverKeyQuery = {
  queryKey: serverKeyKey,
  queryFn: ({ signal }: { signal: AbortSignal }) => fetchServerKey(signal),
  staleTime: 5 * 60_000,
  retry: (n: number, e: unknown) => n < 2 && !(e instanceof ApiError && e.status < 500),
};

export function useServerKey(enabled: boolean) {
  return useQuery({ ...serverKeyQuery, enabled });
}

export function putSubscription(body: SubscriptionBody): Promise<PushDevice> {
  return request<PushDevice>("webpush.subscribe", { body });
}

async function listDevices(signal: AbortSignal): Promise<PushDevice[]> {
  const r = await request<{ devices?: PushDevice[] }>("webpush.devices", { body: {}, signal });
  return Array.isArray(r?.devices) ? r.devices : [];
}

/** Every device the server holds. Read often for a while after an action (a test push), then every 15 seconds. */
export function useDevices(enabled: boolean, fastUntil: number) {
  return useQuery({
    queryKey: devicesKey,
    enabled,
    queryFn: ({ signal }) => listDevices(signal),
    refetchInterval: () => (Date.now() < fastUntil ? 2000 : 15_000),
  });
}

export function sendTest(id: string): Promise<PushDevice> {
  return request<PushDevice>("webpush.test", { params: { id }, body: {} });
}

export function removeDevice(id: string, signal?: AbortSignal): Promise<void> {
  return request<void>("webpush.delete", { params: { id }, signal });
}
