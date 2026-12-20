// Test fixtures. Every identifier here carries FIXTURE_MARKER so that the build
// check can prove none of it reached the production bundle (X-8). All names
// are invented; nothing here is a real machine, person, host or path.
import type { BusEnvelope, DoctorCheck, FleetMemoryHit, MemoryEntry, Meta, Node } from "../src/generated/cockpitapi";

export const FIXTURE_MARKER = "cockpit-fixture";
/** The fixture clock. Unit tests pin it; the browser tests set it to the real time (setFixtureNow). */
export let NOW = Date.parse("2026-12-14T12:00:00Z");
export function setFixtureNow(ms: number): void {
  NOW = ms;
}

const HOUR = 3_600_000;
const MIN = 60_000;
export const ago = (ms: number): string => new Date(NOW - ms).toISOString();
export const minutes = (n: number) => n * MIN;
export const hours = (n: number) => n * HOUR;

export const SHORT_META: Meta = { contract_version: "1.1", mode: "fleet" };
export const FULL_META: Meta = {
  contract_version: "1.1",
  server_version: `0.0.0-${FIXTURE_MARKER}`,
  mode: "fleet",
  capabilities: ["bus", "fleet.nodes", "memory", "memory.search.fts", "stream.typed"],
};
export const metaWith = (capabilities: string[] | undefined, extra: Partial<Meta> = {}): Meta => {
  const m: Meta = { ...FULL_META, ...extra };
  if (capabilities === undefined) delete m.capabilities;
  else m.capabilities = capabilities;
  return m;
};

export const check = (id: string, status: string, mechanism?: string): DoctorCheck =>
  mechanism === undefined ? { id, status } : { id, status, mechanism };

export function doctor(checks: DoctorCheck[], generatedAgoMs = minutes(10)): NonNullable<Node["doctor"]> {
  const c = { total: checks.length, pass: 0, warn: 0, fail: 0, skip: 0 };
  for (const k of checks) if (k.status === "pass" || k.status === "warn" || k.status === "fail" || k.status === "skip") c[k.status]++;
  return { schema_version: 1, generated_at: ago(generatedAgoMs), summary: c, checks };
}

export interface NodeOpts {
  label?: string;
  receivedAgoMs?: number | null; // null: never pushed
  lastSeenAgoMs?: number;
  version?: string;
  commit?: string;
  doctor?: Node["doctor"] | null;
  update?: NonNullable<Node["inventory"]>["update_check"] | null;
  repos?: NonNullable<Node["inventory"]>["repos"];
  overlays?: NonNullable<Node["inventory"]>["overlays"];
}

export function makeNode(slug: string, o: NodeOpts = {}): Node {
  const id = `${FIXTURE_MARKER}-${slug}`;
  const received = o.receivedAgoMs === undefined ? minutes(12) : o.receivedAgoMs;
  const n: Node = { machine_id: id, last_seen: ago(o.lastSeenAgoMs ?? minutes(1)) };
  if (o.label) n.label = o.label;
  if (received !== null) {
    n.inventory_received_at = ago(received);
    n.inventory = {
      version: 1,
      machine_id: id,
      opskit_version: o.version ?? "0.1.0",
      commit: o.commit ?? "a1b2c3d4e5f6",
      os: "linux",
      arch: "amd64",
      collected_at: ago(received),
      ...(o.update === null ? {} : { update_check: o.update ?? { checked_at: ago(hours(2)), update_available: false } }),
      ...(o.repos ? { repos: o.repos } : {}),
      ...(o.overlays ? { overlays: o.overlays } : {}),
    };
  }
  if (o.doctor !== null && o.doctor !== undefined) n.doctor = o.doctor;
  return n;
}

const passing = [check("kit.version", "pass", "live"), check("hooks.git", "pass", "armed"), check("cockpit.stream", "pass", "live")];

/** The spec's example fleet: a failing build host, a stale machine and a healthy one with an update available. */
export function exampleFleet(): Node[] {
  return [
    makeNode("build-01", {
      label: "Build host",
      doctor: doctor([check("kit.version", "pass", "live"), check("hooks.git", "fail", "present-inert"), check("daemon", "fail", "absent"), check("overlay.sync", "warn", "armed")]),
      repos: [
        { slug: "example-app", projection: "full", exists: true },
        { slug: "example-lib", exists: false },
      ],
      overlays: [{ name: "team-overlay", enabled: true, exists: true, head_commit: "1111111aaaa" }],
    }),
    makeNode("ws-b", {
      label: "workstation-b",
      receivedAgoMs: hours(5),
      lastSeenAgoMs: minutes(2),
      version: "0.1.0-rc1",
      doctor: doctor([check("kit.version", "pass", "live"), check("hooks.git", "warn", "armed")], hours(5)),
      repos: [{ slug: "example-app", exists: true }],
    }),
    makeNode("ws-a", {
      label: "workstation-a",
      doctor: doctor([...passing, check("fleet.trust", "skip", "absent")]),
      update: { checked_at: ago(hours(2)), update_available: true, latest_version: "0.2.0", release_url: "https://releases.example.com/ops-kit/0.2.0", prerelease: false },
      repos: [{ slug: "example-app", projection: "full", exists: true }],
      overlays: [{ name: "team-overlay", enabled: true, exists: true, head_commit: "2222222bbbb" }],
    }),
  ];
}

/** A memory search hit. Every id carries the marker so the bundle check can prove none shipped. */
export function makeHit(slug: string, o: Partial<FleetMemoryHit> = {}): FleetMemoryHit {
  return { id: `${FIXTURE_MARKER}-mem-${slug}`, title: `Title of ${slug}`, repo: "example-app", kind: "decision", machine_label: "workstation-a", score: 3.2, created_at: ago(hours(30)), ...o };
}

export function makeEntry(slug: string, o: Partial<MemoryEntry> = {}): MemoryEntry {
  const { score: _score, truncated: _truncated, ...hit } = makeHit(slug);
  void _score;
  void _truncated;
  return { ...hit, ...o };
}

/** A bus message. */
export function makeMessage(slug: string, o: Partial<BusEnvelope> = {}): BusEnvelope {
  return {
    id: `${FIXTURE_MARKER}-msg-${slug}`,
    subject: `Subject of ${slug}`,
    from_project: "svc-a",
    to_project: "example-app",
    kind: "note",
    status: "unread",
    machine_id: "workstation-a",
    created_at: ago(minutes(5)),
    ...o,
  };
}
