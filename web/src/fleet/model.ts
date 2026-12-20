// Derived fleet facts (UI spec section 4, honest-state vocabulary 1.3). Pure
// functions of the wire data and the clock; no React. Nothing here is a
// health judgement the data does not support: a machine is Healthy only with
// fresh data, a doctor summary, no failures, no warnings and no unrecognised
// status (H1, H2).
import { type DoctorCheck, DoctorStatusFail, DoctorStatusPass, DoctorStatusSkip, DoctorStatusWarn, InventoryMaxPushInterval, MechanismAbsent, MechanismArmed, MechanismLive, MechanismPresentInert, type Node } from "../generated/cockpitapi";
import { ageMs, isFuture, parseTime } from "../lib/time";
import { httpsLink, shortCommit, type SafeLink } from "../lib/text";

/** Inventory older than twice the longest push interval is stale (ADR-0007 6.4). */
/** The honest-state vocabulary, in display order (the contract defines the four values; this is their order). */
export const MECHANISMS = [MechanismAbsent, MechanismPresentInert, MechanismArmed, MechanismLive] as const;

export const STALE_AFTER_MS = 2 * InventoryMaxPushInterval;

// ---- freshness -----------------------------------------------------------

export type Freshness =
  | { kind: "fresh"; ageMs: number }
  | { kind: "stale"; ageMs: number }
  /** No inventory has ever been received: the data is simply not reported. */
  | { kind: "not-reported" }
  /**
   * inventory_received_at is a SERVER timestamp, so it cannot honestly be in
   * the future of the server's own clock: whatever the cause, its age is
   * unknown, so the data is neither fresh nor stale.
   */
  | { kind: "clock-skew"; aheadMs: number };

/** Stale is decided by inventory_received_at only; last_seen never counts (FB-2). */
export function freshness(node: Node, now: number): Freshness {
  const age = ageMs(node.inventory_received_at, now);
  if (age === null || !node.inventory) return { kind: "not-reported" };
  if (isFuture(age)) return { kind: "clock-skew", aheadMs: -age };
  return age > STALE_AFTER_MS ? { kind: "stale", ageMs: age } : { kind: "fresh", ageMs: age };
}

// ---- health --------------------------------------------------------------

export interface CheckCounts {
  total: number;
  pass: number;
  warn: number;
  fail: number;
  skip: number;
  /** Checks whose status is none of pass|warn|fail|skip. */
  unrecognised: number;
}

export function countChecks(checks: readonly DoctorCheck[] | null | undefined): CheckCounts {
  const c: CheckCounts = { total: 0, pass: 0, warn: 0, fail: 0, skip: 0, unrecognised: 0 };
  for (const k of checks ?? []) {
    c.total++;
    switch (k.status) {
      case DoctorStatusPass:
        c.pass++;
        break;
      case DoctorStatusWarn:
        c.warn++;
        break;
      case DoctorStatusFail:
        c.fail++;
        break;
      case DoctorStatusSkip:
        c.skip++;
        break;
      default:
        c.unrecognised++;
    }
  }
  return c;
}

export type Health =
  | { kind: "fail"; counts: CheckCounts }
  | { kind: "warn"; counts: CheckCounts }
  | { kind: "unrecognised"; counts: CheckCounts }
  | { kind: "healthy"; counts: CheckCounts }
  /** Inventory is older than twice the push interval; counts are what it last said. */
  | { kind: "stale"; lastKnown: CheckCounts | undefined }
  /** No doctor summary, or one with no checks: never zero counts, never Healthy (FB-1). */
  | { kind: "not-reported"; reason: "no-doctor" | "no-checks" | "no-inventory" | "clock-skew" };

export function healthOf(node: Node, now: number): Health {
  const fresh = freshness(node, now);
  const counts = node.doctor ? countChecks(node.doctor.checks) : undefined;
  if (fresh.kind === "stale") return { kind: "stale", lastKnown: counts && counts.total > 0 ? counts : undefined };
  if (fresh.kind === "clock-skew") return { kind: "not-reported", reason: "clock-skew" };
  if (fresh.kind === "not-reported") return { kind: "not-reported", reason: "no-inventory" };
  if (!counts) return { kind: "not-reported", reason: "no-doctor" };
  if (counts.total === 0) return { kind: "not-reported", reason: "no-checks" };
  if (counts.fail > 0) return { kind: "fail", counts };
  if (counts.warn > 0) return { kind: "warn", counts };
  if (counts.unrecognised > 0) return { kind: "unrecognised", counts };
  return { kind: "healthy", counts };
}

// ---- update state --------------------------------------------------------

export type UpdateState =
  /** No inventory: nothing is known about updates. */
  | { kind: "not-reported" }
  /** No update check, or one with no checked_at: never "Current" without it. */
  | { kind: "never-checked" }
  | { kind: "current"; checkedAt: string; ageMs: number | null }
  | {
      kind: "available";
      checkedAt: string;
      latest: string | undefined;
      prerelease: boolean;
      link: SafeLink | null;
    };

export function updateStateOf(node: Node, now: number): UpdateState {
  if (!node.inventory) return { kind: "not-reported" };
  const u = node.inventory.update_check;
  if (!u || parseTime(u.checked_at) === null) return { kind: "never-checked" };
  if (u.update_available) {
    return {
      kind: "available",
      checkedAt: u.checked_at,
      latest: u.latest_version || undefined,
      prerelease: !!u.prerelease,
      link: httpsLink(u.release_url),
    };
  }
  return { kind: "current", checkedAt: u.checked_at, ageMs: ageMs(u.checked_at, now) };
}

/**
 * True when what a node reports can be shown as current. Everything derived
 * from inventory that is stale, unverifiable or absent renders in the stale
 * tone and says "as last reported", never in a success tone (UI spec 1.3, H1).
 */
export function isTrusted(node: Node, now: number): boolean {
  return freshness(node, now).kind === "fresh";
}

// ---- mechanism / check display ------------------------------------------

export type CheckDisplay =
  | { kind: "skipped" } // status skip: shown as Skipped, never as Absent (FB-5)
  | { kind: "mechanism"; mechanism: string; recognised: boolean }
  | { kind: "no-mechanism" };

export function checkDisplay(check: DoctorCheck): CheckDisplay {
  if (check.status === DoctorStatusSkip) return { kind: "skipped" };
  if (!check.mechanism) return { kind: "no-mechanism" };
  const known = (MECHANISMS as readonly string[]).includes(check.mechanism);
  return { kind: "mechanism", mechanism: check.mechanism, recognised: known };
}

export function mechanismCounts(checks: readonly DoctorCheck[] | null | undefined): Record<string, number> {
  const out: Record<string, number> = {};
  for (const k of checks ?? []) {
    if (k.status === DoctorStatusSkip || !k.mechanism) continue;
    out[k.mechanism] = (out[k.mechanism] ?? 0) + 1;
  }
  return out;
}

/** Check ids reported by other fresh machines but not by this one (FB-6 "n/r"). */
export function notReportedHere(node: Node, all: readonly Node[], now: number): string[] {
  const mine = new Set((node.doctor?.checks ?? []).map((c) => c.id));
  const others = new Set<string>();
  for (const n of all) {
    if (n.machine_id === node.machine_id || freshness(n, now).kind !== "fresh") continue;
    for (const c of n.doctor?.checks ?? []) if (!mine.has(c.id)) others.add(c.id);
  }
  return [...others].sort();
}

// ---- names ---------------------------------------------------------------

export function machineName(node: Node): string {
  return node.label || node.machine_id;
}

// ---- version skew and overlay drift (derived; inputs named) --------------

export interface VersionGroup {
  version: string;
  commit: string | undefined;
  count: number;
}
export interface Skew {
  /** Fresh machines that report an opskit_version: the inputs. */
  considered: number;
  total: number;
  staleExcluded: number;
  notReportedExcluded: number;
  noVersion: number;
  groups: VersionGroup[];
  skewed: boolean;
}

export function versionSkew(nodes: readonly Node[], now: number): Skew {
  const groupsByKey = new Map<string, VersionGroup>();
  let considered = 0;
  let staleExcluded = 0;
  let notReportedExcluded = 0;
  let noVersion = 0;
  for (const n of nodes) {
    const f = freshness(n, now);
    if (f.kind === "stale") staleExcluded++;
    else if (f.kind === "not-reported" || f.kind === "clock-skew") notReportedExcluded++;
    else if (!n.inventory?.opskit_version) noVersion++;
    else {
      considered++;
      const version = n.inventory.opskit_version;
      const key = `${version}\u0000${n.inventory.commit ?? ""}`;
      const g = groupsByKey.get(key);
      if (g) g.count++;
      else groupsByKey.set(key, { version, commit: shortCommit(n.inventory.commit), count: 1 });
    }
  }
  // Group by version; split by commit only when one version has several commits.
  const byVersion = new Map<string, VersionGroup[]>();
  for (const g of groupsByKey.values()) byVersion.set(g.version, [...(byVersion.get(g.version) ?? []), g]);
  const groups: VersionGroup[] = [];
  for (const list of byVersion.values()) {
    if (list.length === 1) groups.push({ version: list[0]!.version, commit: undefined, count: list[0]!.count });
    else groups.push(...list);
  }
  groups.sort((a, b) => b.count - a.count || a.version.localeCompare(b.version, undefined, { numeric: true }));
  return {
    considered,
    total: nodes.length,
    staleExcluded,
    notReportedExcluded,
    noVersion,
    groups,
    skewed: new Set(groups.map((g) => g.version)).size > 1 || groups.length > 1,
  };
}

/** Overlay names whose head_commit differs between this machine and another fresh one (derived). */
export function overlayDrift(node: Node, all: readonly Node[], now: number): Map<string, string[]> {
  const out = new Map<string, string[]>();
  if (freshness(node, now).kind !== "fresh") return out;
  for (const o of node.inventory?.overlays ?? []) {
    if (!o.head_commit) continue;
    const differing: string[] = [];
    for (const other of all) {
      if (other.machine_id === node.machine_id || freshness(other, now).kind !== "fresh") continue;
      const match = other.inventory?.overlays?.find((x) => x.name === o.name);
      if (match?.head_commit && match.head_commit !== o.head_commit) differing.push(other.machine_id);
    }
    if (differing.length) out.set(o.name, differing);
  }
  return out;
}

// ---- board summary -------------------------------------------------------

export interface Summary {
  machines: number;
  failing: number;
  warning: number;
  unrecognised: number;
  stale: number;
  notReported: number;
  healthy: number;
  updateAvailable: number;
}

export function summarize(nodes: readonly Node[], now: number): Summary {
  const s: Summary = { machines: nodes.length, failing: 0, warning: 0, unrecognised: 0, stale: 0, notReported: 0, healthy: 0, updateAvailable: 0 };
  for (const n of nodes) {
    const h = healthOf(n, now);
    if (h.kind === "fail") s.failing++;
    else if (h.kind === "warn") s.warning++;
    else if (h.kind === "unrecognised") s.unrecognised++;
    else if (h.kind === "stale") s.stale++;
    else if (h.kind === "not-reported") s.notReported++;
    else s.healthy++;
    // Stale data is excluded from update counts as well as from Healthy.
    if (h.kind !== "stale" && updateStateOf(n, now).kind === "available") s.updateAvailable++;
  }
  return s;
}

// ---- sorting -------------------------------------------------------------

export type SortKey = "health" | "machine" | "version" | "update" | "dataAge" | "lastContact";
export type SortDir = "asc" | "desc";
export const SORT_KEYS: readonly SortKey[] = ["health", "machine", "version", "update", "dataAge", "lastContact"];
export const DEFAULT_SORT: { key: SortKey; dir: SortDir } = { key: "health", dir: "asc" };

/**
 * Problem rank, lowest first: fail, then warn (and unrecognised), then stale,
 * then not reported, then update available, then everything else. Not-reported
 * data sorts ahead of Healthy because it is not green (H1).
 */
export function problemRank(node: Node, now: number): number {
  const h = healthOf(node, now);
  switch (h.kind) {
    case "fail":
      return 0;
    case "warn":
    case "unrecognised":
      return 1;
    case "stale":
      return 2;
    case "not-reported":
      return 3;
    default:
      return updateStateOf(node, now).kind === "available" ? 4 : 5;
  }
}

function updateRank(n: Node, now: number): number {
  switch (updateStateOf(n, now).kind) {
    case "available":
      return 0;
    case "never-checked":
      return 1;
    case "not-reported":
      return 2;
    default:
      return 3;
  }
}

const collator = new Intl.Collator(undefined, { numeric: true, sensitivity: "base" });

function byName(a: Node, b: Node): number {
  return collator.compare(machineName(a), machineName(b)) || collator.compare(a.machine_id, b.machine_id);
}

export function sortNodes(nodes: readonly Node[], key: SortKey, dir: SortDir, now: number): Node[] {
  const sign = dir === "asc" ? 1 : -1;
  const value = (n: Node): number | string => {
    switch (key) {
      case "health":
        return problemRank(n, now);
      case "machine":
        return machineName(n);
      case "version":
        return n.inventory?.opskit_version ?? "";
      case "update":
        return updateRank(n, now);
      case "dataAge":
        return Math.max(0, ageMs(n.inventory_received_at, now) ?? Number.POSITIVE_INFINITY);
      case "lastContact":
        return Math.max(0, ageMs(n.last_seen, now) ?? Number.POSITIVE_INFINITY);
    }
  };
  return [...nodes].sort((a, b) => {
    const va = value(a);
    const vb = value(b);
    let c: number;
    if (typeof va === "number" && typeof vb === "number") c = va === vb ? 0 : va < vb ? -1 : 1;
    else c = collator.compare(String(va), String(vb));
    return sign * c || byName(a, b);
  });
}
