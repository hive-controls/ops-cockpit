// The Bus inbox's data rules (UI spec section 6): what the URL holds, how a
// status reads, what an empty list says, and the commands shown beside the
// view. Pure functions; the view only renders what they return.
import { BusMaxProjectBytes, type BusEnvelope } from "../generated/cockpitapi";
import type { BusFilters } from "../api/bus";
import { commandArg } from "../lib/text";
import { parseTime } from "../lib/time";

export interface StatusOption {
  value: string;
  label: string;
}

/** The Status filter, in the spec's order. "open" is the default (as `opskit bus inbox --status open`). */
export const STATUS_OPTIONS: readonly StatusOption[] = [
  { value: "open", label: "Open" },
  { value: "unread", label: "Unread" },
  { value: "in_progress", label: "In progress" },
  { value: "done", label: "Done" },
  { value: "failed", label: "Failed" },
  { value: "all", label: "All" },
];
export const DEFAULT_STATUS = "open";

/** The server counts include_read only for these (internal/bus list.go statusClause); for the others it has no effect. */
export const READ_FILTER_APPLIES = ["open", "unread"] as const;
export const includeReadApplies = (status: string): boolean => (READ_FILTER_APPLIES as readonly string[]).includes(status);

/** A project slug the server accepts (internal/bus validIdent): letters, digits and . _ : @ + ~ -, up to 128 bytes. */
export const PROJECT_RULE = /^[A-Za-z0-9._:@+~-]+$/;
export function validProject(p: string): boolean {
  return p === "" || (p.length <= BusMaxProjectBytes && PROJECT_RULE.test(p) && p !== "." && p !== "..");
}

/** Reads ?project&status&read. An unknown status falls back to the default. */
export function parseBusParams(search: string): BusFilters {
  const p = new URLSearchParams(search);
  const status = p.get("status") ?? DEFAULT_STATUS;
  return {
    project: (p.get("project") ?? "").trim(),
    status: STATUS_OPTIONS.some((o) => o.value === status) ? status : DEFAULT_STATUS,
    includeRead: p.get("read") === "1",
  };
}

/** The query string for a filter set, leaving out what is at its default. */
export function busSearchString(f: BusFilters): string {
  const s = new URLSearchParams();
  if (f.project) s.set("project", f.project);
  if (f.status !== DEFAULT_STATUS) s.set("status", f.status);
  if (f.includeRead) s.set("read", "1");
  const t = s.toString();
  return t ? `?${t}` : "";
}

export const busListHref = (f: BusFilters): string => `/bus${busSearchString(f)}`;
export const busMessageHref = (id: string, f: BusFilters): string => `/bus/${encodeURIComponent(id)}${busSearchString(f)}`;

export const DEFAULT_FILTERS: BusFilters = { project: "", status: DEFAULT_STATUS, includeRead: false };
export const filtersAreDefault = (f: BusFilters): boolean => f.project === "" && f.status === DEFAULT_STATUS && !f.includeRead;

const statusLabel = (v: string): string => STATUS_OPTIONS.find((o) => o.value === v)?.label ?? v;

/** The active filters in words, for the caption and the empty state: "open messages · all projects". */
export function filterWords(f: BusFilters): { status: string; project: string; read: string } {
  return {
    status: f.status === "all" ? "messages of every status" : `${statusLabel(f.status).toLowerCase()} messages`,
    project: f.project ? `project ${f.project}` : "all projects",
    read: includeReadApplies(f.status) ? (f.includeRead ? "read messages included" : "read messages not included") : "",
  };
}

export type StatusKind = "unread" | "in-progress" | "lease-expired" | "done" | "failed" | "unrecognised" | "not-reported";

export interface StatusView {
  kind: StatusKind;
  word: string;
  /** The status as the server sent it, for an unrecognised one. */
  raw: string;
}

/**
 * How a message's status reads (BI-4, BI-5): an in_progress message past its
 * lease is "Lease expired (derived)"; a status this app does not know is shown
 * verbatim and called unrecognised; no status at all is "not reported".
 */
export function statusView(m: Pick<BusEnvelope, "status" | "lease_until">, nowMs: number): StatusView {
  const raw = (m.status ?? "").trim();
  switch (raw) {
    case "unread":
      return { kind: "unread", word: "Unread", raw };
    case "in_progress": {
      const lease = parseTime(m.lease_until);
      return lease !== null && lease < nowMs ? { kind: "lease-expired", word: "Lease expired (derived)", raw } : { kind: "in-progress", word: "In progress", raw };
    }
    case "done":
      return { kind: "done", word: "Done", raw };
    case "failed":
      return { kind: "failed", word: "Failed", raw };
    case "":
      return { kind: "not-reported", word: "Not reported", raw };
    default:
      return { kind: "unrecognised", word: "Unrecognized status", raw };
  }
}

/** "3 unread of 50 loaded": counts loaded messages only, never the server's total. */
export function loadedLine(messages: readonly BusEnvelope[]): string {
  const unread = messages.filter((m) => (m.status ?? "") === "unread" && !m.read_at).length;
  return `${unread} unread of ${messages.length} loaded`;
}

/**
 * The untrusted-content notice fails closed (BI-6): every kind carries it
 * except the two that ask nothing of the reader, so an unknown kind, an
 * absent one and a differently-cased one all get it.
 */
export const QUIET_KINDS: readonly string[] = ["note", "ack"];
export const needsNotice = (kind: string | undefined): boolean => !QUIET_KINDS.includes(kind ?? "");

/** `opskit bus inbox` with the filters the view has on, every value under the TerminalCommand rule. */
export function inboxCommand(f: BusFilters): string {
  let c = `opskit bus inbox --project ${f.project ? commandArg(f.project, "<project>") : '""'}`;
  if (f.status !== DEFAULT_STATUS) c += ` --status ${f.status}`;
  else c += " --status open";
  if (f.includeRead && includeReadApplies(f.status)) c += " --include-read";
  return c;
}

export const getCommand = (id: string, project?: string): string =>
  `opskit bus get ${commandArg(id, "<message-id>")}${project ? ` --project ${commandArg(project, "<project>")}` : ""}`;

/** Repo slugs found in the node inventories, sorted and unique: the Project filter's suggestions. */
export function projectSuggestions(slugsPerNode: ReadonlyArray<readonly string[]>): string[] {
  return [...new Set(slugsPerNode.flat())].filter((s) => s !== "" && validProject(s)).sort((a, b) => a.localeCompare(b));
}

/** A message's sender and recipient as one line: project and agent where present. */
export function party(project: string | undefined, agent: string | undefined): string {
  const p = (project ?? "").trim();
  const a = (agent ?? "").trim();
  return p && a ? `${p}/${a}` : p || a || "";
}
