// What the shell does for web push, loaded on demand so the initial route stays within its budget. On load: register
// the worker when the server offers web push and the browser can use it (design 1.2), with no prompt; follow the
// worker's request to bring up the Approvals view after a tap. At sign-out: remove this browser's subscription first
// (design 1.4), bounded in time so sign-out never waits on it.
import type { QueryClient } from "@tanstack/react-query";
import { removeDevice, serverKeyQuery } from "../api/webpush";
import { getPushDevice, setPushDevice } from "../lib/prefs";
import { existingSubscription, onOpenApprovals, register, support } from "./browser";

/** Starts web push for this page; the returned function stops listening to the worker. */
export async function startPush(qc: QueryClient, open: () => void): Promise<() => void> {
  if (support() !== "supported") return () => undefined;
  const key = await qc.fetchQuery(serverKeyQuery);
  if (!key) return () => undefined;
  register();
  return onOpenApprovals(open);
}

/** How long sign-out waits for each step of removing this device. */
export const SIGN_OUT_STEP_MS = 3000;

const within = <T>(p: Promise<T>, ms: number) =>
  Promise.race([p, new Promise<never>((_, reject) => setTimeout(() => reject(new Error("timed out")), ms))]);

/**
 * Removes this browser's subscription from the server and from the browser. Never throws: a failure leaves a device
 * the push service will refuse once it is unsubscribed, and `ops-cockpit web-push forget` removes it.
 */
export async function forgetThisDevice(): Promise<void> {
  const id = getPushDevice();
  if (id) {
    const ctl = new AbortController();
    const t = setTimeout(() => ctl.abort(), SIGN_OUT_STEP_MS);
    await removeDevice(id, ctl.signal).catch(() => undefined);
    clearTimeout(t);
  }
  try {
    const sub = await within(existingSubscription(), SIGN_OUT_STEP_MS);
    if (sub) await within(sub.unsubscribe(), SIGN_OUT_STEP_MS);
  } catch {
    /* the browser did not answer in time */
  }
  setPushDevice(undefined);
}
