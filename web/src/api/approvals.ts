// Phone approval (contract 1.9 and 1.10, capability "approvals"). Nothing here runs unless /v1/meta lists the
// capability: every hook takes `enabled`, and the routes and the nav item exist only then (App.tsx, shell/nav.ts).
// approve, deny and complete are person routes: the browser sends them with the session cookie and its own Origin, and
// request() never sets an Authorization header (a bearer token is never a person, approvals.go in the contract).
import { useEffect } from "react";
import { useQuery, useQueryClient, type QueryClient, type QueryKey } from "@tanstack/react-query";
import {
  ApprovalListDecided,
  ApprovalListMaxLimit,
  ApprovalListPending,
  QueryLimit,
  QueryState,
  type Approval,
  type ApprovalAssertion,
  type ApprovalDenyRequest,
  type ApprovalListResponse,
  type Enrolment,
  type EnrolmentCompletion,
} from "../generated/cockpitapi";
import { lifeEnd, type ApprovalWithHints } from "../approvals/model";
import { serverNow } from "../lib/time";
import { request } from "./http";

/** Every approvals query key starts here; an `approvals` wake refetches what is under it (live/wake.ts). */
export const approvalsKey = ["approvals"] as const;
export const pendingApprovalsKey = ["approvals", "pending"] as const;
export const decidedApprovalsKey = ["approvals", "decided"] as const;
export const approvalKey = (id: string) => ["approvals", "one", id] as const;

/**
 * The keys an `approvals` wake refetches. The wake's data is the request id only: the lists and that request refetch;
 * the read is the normal route, so a forged wake costs one pull and changes nothing.
 */
export function approvalsWakeKeys(id: string | undefined): QueryKey[] {
  return id ? [pendingApprovalsKey, decidedApprovalsKey, approvalKey(id)] : [approvalsKey];
}

async function list(state: string, signal: AbortSignal): Promise<ApprovalWithHints[]> {
  const r = await request<ApprovalListResponse>("approvals.list", { query: { [QueryState]: state, [QueryLimit]: String(ApprovalListMaxLimit) }, signal });
  return Array.isArray(r?.approvals) ? r.approvals : [];
}

/** The pending requests: the view's cards and the nav dot read this one query. */
export function usePendingApprovals(enabled: boolean) {
  return useQuery({ queryKey: pendingApprovalsKey, enabled, queryFn: ({ signal }) => list(ApprovalListPending, signal) });
}

/**
 * Reads the pending list again when its earliest request runs out of time by the server's rule: no wake arrives for an
 * expiry, so without this the nav dot would stay on until something else woke the list.
 */
export function useRereadAtLifeEnd(list: ApprovalWithHints[] | undefined): void {
  const qc = useQueryClient();
  const ends = (list ?? []).map(lifeEnd).filter((t): t is number => t !== null);
  const next = ends.length ? Math.min(...ends) : null;
  useEffect(() => {
    if (next === null) return;
    const wait = next - serverNow();
    // A second past the end, so the server's own clock has passed it too; never sooner than 5 s again if it has not.
    // Every approvals query reads again: the request leaves the pending list and joins the decided one.
    const t = setTimeout(() => void qc.invalidateQueries({ queryKey: approvalsKey }), wait > 0 ? wait + 1000 : 5000);
    return () => clearTimeout(t);
  }, [next, qc]);
}

export function useDecidedApprovals(enabled: boolean) {
  return useQuery({ queryKey: decidedApprovalsKey, enabled, queryFn: ({ signal }) => list(ApprovalListDecided, signal) });
}

/** One request, as stored now: the card of a request this page decided, and the re-read after a 409 or an expiry. */
export function useApproval(id: string, enabled: boolean) {
  return useQuery({
    queryKey: approvalKey(id),
    enabled,
    queryFn: ({ signal }) => request<ApprovalWithHints>("approvals.get", { params: { id }, signal }),
  });
}

/** Re-reads a request and the lists (after a decision, a 409, or the end of the page's own count). */
export function rereadApproval(qc: QueryClient, id: string): Promise<unknown> {
  return Promise.all(approvalsWakeKeys(id).map((k) => qc.invalidateQueries({ queryKey: k, exact: true })));
}

/** How long after the page's own count ends it reads again: the server's clock must have passed the end too. */
export const REREAD_AFTER_END_MS = 1000;

/** POST approve: the raw assertion exactly as the browser gave it, base64url. Sent once; a 409 is never retried. */
export function postApprove(id: string, assertion: ApprovalAssertion): Promise<Approval> {
  return request<Approval>("approvals.approve", { params: { id }, body: assertion });
}

/** POST deny, with the person's optional reason ("{}" when there is none). */
export function postDeny(id: string, reason: string): Promise<Approval> {
  const body: ApprovalDenyRequest = reason === "" ? {} : { reason };
  return request<Approval>("approvals.deny", { params: { id }, body });
}

/** GET one enrolment. The page reads it once: there is no wake for an enrolment, and the page counts down by itself. */
export function fetchEnrolment(id: string, signal?: AbortSignal): Promise<Enrolment> {
  return request<Enrolment>("approvals.enrolment.get", { params: { id }, signal });
}

/** POST complete: the new passkey and its proof, exactly as the browser gave them. */
export function postCompletion(id: string, completion: EnrolmentCompletion): Promise<Enrolment> {
  return request<Enrolment>("approvals.enrolment.complete", { params: { id }, body: completion });
}
