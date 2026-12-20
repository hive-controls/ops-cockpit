import type { SessionRequest } from "../generated/cockpitapi";
import { request } from "./http";

/**
 * Exchanges the login secret for the session cookie (POST /v1/session). The
 * secret exists only as this argument: it is placed in the request body and
 * nowhere else, never logged, stored or kept in a query.
 */
export function signIn(loginSecret: string): Promise<void> {
  const body: SessionRequest = { login_secret: loginSecret };
  return request<void>("session.create", { body });
}

export function signOut(): Promise<void> {
  return request<void>("session.delete");
}
